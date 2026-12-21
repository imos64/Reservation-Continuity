export type Workshop = {
  id: string
  title: string
  starts_at: string
  capacity: number
  remaining: number
}

export type Receipt = {
  id: string
  session_id: string
  state: 'pending' | 'confirmed' | 'sold_out'
  accepted_at: string
  decided_at: string | null
}

export type Account = { scope: string; workshops: Workshop[]; receipts: Receipt[] }

export class ApiError extends Error {
  constructor(readonly status: number) {
    super(`Request failed (${status})`)
  }
}

export function sessionChanged(error: unknown) {
  return error instanceof ApiError && (error.status === 401 || error.status === 412)
}

async function request(path: string, options: RequestInit = {}) {
  const response = await fetch(path, { credentials: 'same-origin', cache: 'no-store', ...options })
  if (!response.ok) throw new ApiError(response.status)
  return response
}

export async function loadAccount(signal: AbortSignal): Promise<Account> {
  const [sessions, bookings] = await Promise.all([
    request('/v1/sessions', { signal }),
    request('/v1/requests', { signal }),
  ])
  const scope = sessions.headers.get('Reservation-Scope')
  if (!scope || scope !== bookings.headers.get('Reservation-Scope')) throw new ApiError(412)
  const [workshops, receipts] = await Promise.all([sessions.json(), bookings.json()])
  return { scope, workshops, receipts }
}

export async function readReceipt(id: string, scope: string, signal: AbortSignal): Promise<Receipt> {
  const response = await request('/v1/requests/' + encodeURIComponent(id), {
    signal,
    headers: { 'If-Reservation-Scope': scope },
  })
  return response.json()
}

// Only an unresolved attempt needs a durable key. Once the API identifies the
// receipt, My reservations is authoritative on this browser and other devices.
function storageKey(scope: string, workshop: string) {
  return 'rc.booking.v1.' + scope + '.' + workshop
}

export function savedAttempt(scope: string, workshop: string) {
  try {
    return localStorage.getItem(storageKey(scope, workshop))
  } catch {
    return null
  }
}

export class StorageError extends Error {}

export async function submit(scope: string, workshop: string): Promise<Receipt> {
  const name = storageKey(scope, workshop)
  let key: string
  try {
    key = localStorage.getItem(name) || crypto.randomUUID()
    localStorage.setItem(name, key)
  } catch {
    throw new StorageError()
  }

  const response = await fetch('/v1/requests', {
    method: 'POST',
    credentials: 'same-origin',
    headers: {
      'Content-Type': 'application/json',
      'Idempotency-Key': key,
      'If-Reservation-Scope': scope,
    },
    body: JSON.stringify({ session_id: workshop }),
    signal: AbortSignal.timeout(15000),
  })

  let receipt: Receipt
  if (response.status === 409) {
    // Another browser may already have booked this workshop with its own key.
    const existing = response.headers.get('Location')?.match(/^\/v1\/requests\/([a-f\d-]{36})$/i)
    if (!existing) throw new ApiError(409)
    receipt = await readReceipt(existing[1], scope, AbortSignal.timeout(15000))
  } else {
    if (!response.ok) throw new ApiError(response.status)
    receipt = await response.json()
  }
  if (!receipt.id || receipt.session_id !== workshop) throw new ApiError(409)
  try {
    if (localStorage.getItem(name) === key) localStorage.removeItem(name)
  } catch {
    // A replay with the saved key still resolves to this receipt.
  }
  return receipt
}
