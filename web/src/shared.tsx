import type { Receipt } from './api'

const paths = {
  ticket: 'M2 5h20v5a2 2 0 0 0 0 4v5H2v-5a2 2 0 0 0 0-4Z M17 5v2m0 3v1m0 3v1m0 3v1',
  calendar: 'M5 5h14q2 0 2 2v12q0 2-2 2H5q-2 0-2-2V7q0-2 2-2ZM7 2v6m10-6v6M3 11h18',
  refresh: 'M21 10a9 9 0 1 0 0 5M21 4v6h-6',
  clock: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0ZM12 6v6l4 2',
  info: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0ZM12 11v6m0-10v.4',
  arrow: 'M2 12h19m-7-7 7 7-7 7',
  check: 'm5 12 5 5L20 7',
}

export function Icon({ name }: { name: keyof typeof paths }) {
  return (
    <svg className={name} aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor"
      strokeWidth={name === 'check' ? 3 : 1.65} strokeLinecap="round" strokeLinejoin="round">
      <path d={paths[name]} />
    </svg>
  )
}

export function datePart(value: string, options: Intl.DateTimeFormatOptions) {
  return new Date(value).toLocaleString('en-US', { ...options, timeZone: 'UTC' })
}

export function startTime(value: string) {
  return datePart(value, { hour: 'numeric', minute: '2-digit' }) + ' UTC'
}

export function dateTime(value: string) {
  return datePart(value, { weekday: 'short', month: 'short', day: 'numeric', year: 'numeric' })
    + ' · ' + startTime(value)
}

export function Status({ state }: Pick<Receipt, 'state'>) {
  const label = { pending: 'Pending', confirmed: 'Confirmed', sold_out: 'Sold out' }
  return <span className={'status ' + state}>{label[state]}</span>
}

export const receiptLink = (id: string) => '#receipt/' + id
