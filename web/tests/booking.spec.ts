import { execFile } from 'node:child_process'
import { join } from 'node:path'
import { promisify } from 'node:util'
import { expect, test, type Page, type Route } from '@playwright/test'

const run = promisify(execFile)
const bin = process.env.RC_BIN_DIR
const database = process.env.DATABASE_URL
if (!bin || !database) throw new Error('Set RC_BIN_DIR and DATABASE_URL for a fresh browser test database.')
const target = new URL(database)
const loopback = new Set(['127.0.0.1', 'localhost', '[::1]'])
const api = new URL(process.env.RC_API_ORIGIN || 'http://127.0.0.1:8080')
if (!loopback.has(api.hostname) || !loopback.has(target.hostname) ||
    ['host', 'hostaddr', 'service', 'servicefile', 'dbname'].some(key => target.searchParams.has(key))) {
  throw new Error('The browser tests require a disposable loopback API and database.')
}

async function signIn(page: Page, participant: string) {
  const { stdout } = await run(join(bin!, 'participant-session'), ['-participant', participant])
  const [name, value] = stdout.trim().split('=')
  await page.context().addCookies([{ name, value, url: 'http://127.0.0.1:4173', httpOnly: true }])
}

const allocate = () => run(join(bin!, 'allocation-worker'), ['-once'], { timeout: 10000 })
const requestSeat = (page: Page) => page.getByRole('button', { name: 'Request a seat' })
const status = (page: Page) => page.getByRole('region', { name: 'Booking receipt' }).locator('.status')

function monitor(page: Page, expectedResourceErrors: string[] = []) {
  const problems: string[] = []
  page.on('pageerror', error => problems.push(error.message))
  page.on('console', message => {
    if (!['warning', 'error'].includes(message.type())) return
    if (message.text().startsWith('Failed to load resource') &&
      expectedResourceErrors.some(code => message.text().includes(code))) return
    problems.push(message.text())
  })
  return problems
}

async function verifyLayout(page: Page) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  await expect(page.locator('vite-error-overlay')).toHaveCount(0)
}

test('double-click, lose a committed reply, reload and recover in two browsers', async ({ page, browser }, info) => {
  const problems = monitor(page, ['ERR_FAILED', '503'])
  await signIn(page, 'participant-a')
  await page.setViewportSize({ width: 1488, height: 1058 })
  await page.goto('/')
  await expect(page).toHaveTitle('Reservation Continuity')
  await expect(page.getByRole('heading', { name: 'Workshops' })).toBeVisible()
  await expect(page.getByRole('button', { name: /Introduction to pottery/ })).toContainText('1 seat left')
  await expect(page.getByText(/secured only when/)).toBeVisible()
  await verifyLayout(page)
  await page.screenshot({ path: info.outputPath('selection-desktop.png') })
  await page.setViewportSize({ width: 390, height: 844 })
  await verifyLayout(page)
  await expect(requestSeat(page)).toBeInViewport({ ratio: 1 })
  await page.screenshot({ path: info.outputPath('selection-mobile.png'), fullPage: true })

  const keys: string[] = []
  let original = ''
  await page.route('**/v1/requests', async route => {
    if (route.request().method() !== 'POST') return route.continue()
    const key = route.request().headers()['idempotency-key']
    expect(key).toBeTruthy()
    expect(await page.evaluate(k => Object.values(localStorage).includes(k), key)).toBe(true)
    keys.push(key)
    if (keys.length > 1) return route.continue()
    // Forward the real admission but drop the reply before it reaches React.
    const response = await route.fetch()
    expect(response.status()).toBe(202)
    original = (await response.json()).id
    expect(response.headers().location).toBe('/v1/requests/' + original)
    const stored = await page.request.get('/v1/requests/' + original)
    expect(await stored.json()).toMatchObject({ id: original, state: 'pending', session_id: 'workshop-42' })
    await route.abort('failed')
  })

  await requestSeat(page).dblclick()
  const retry = page.getByRole('button', { name: 'Check my request' })
  await expect(retry).toBeVisible()
  expect(keys).toHaveLength(1)
  await page.screenshot({ path: info.outputPath('retry-mobile.png'), fullPage: true })
  await page.reload()
  await expect(retry).toBeVisible()
  // The replay returns the pending receipt. Keep it visible even if
  // the first poll fails and the workshop list is unavailable.
  const unavailable = (route: Route) => route.fulfill({
    status: 503, json: { error: 'temporary failure' },
  })
  await page.route('**/v1/sessions', unavailable)
  await page.route('**/v1/requests/*', unavailable)
  await retry.click()
  await expect(page.getByRole('alert')).toContainText('Checking again shortly')
  await expect(status(page)).toHaveText('Pending')
  await page.screenshot({ path: info.outputPath('pending-offline-mobile.png'), fullPage: true })
  await page.unroute('**/v1/sessions', unavailable)
  await page.unroute('**/v1/requests/*', unavailable)
  expect(keys).toEqual([keys[0], keys[0]])
  await expect(page.locator('code')).toHaveText(original)
  await expect(page.getByText('Accepted', { exact: true })).toBeVisible()
  await expect(page.locator('dd time')).toHaveAttribute('datetime', /T/)
  await page.goBack()
  await expect(page.getByRole('link', { name: 'View receipt' })).toBeVisible()
  await page.goForward()
  await expect(status(page)).toHaveText('Pending')
  await page.reload()
  await expect(status(page)).toHaveText('Pending')
  await verifyLayout(page)

  const other = await browser.newPage()
  const secondProblems = monitor(other)
  try {
    await signIn(other, 'participant-a')
    await other.goto('/')
    expect(await other.evaluate(() => localStorage.length)).toBe(0)
    await other.getByRole('link', { name: 'My reservations' }).click()
    const entry = other.getByRole('link', { name: /Introduction to pottery/ })
    await expect(entry).toBeVisible()
    await other.screenshot({ path: info.outputPath('reservations-desktop.png') })
    await entry.click()
    await expect(other.locator('code')).toHaveText(original)
    await expect(status(other)).toHaveText('Pending')

    await allocate()
    for (const device of [page, other]) {
      await expect(status(device)).toHaveText('Confirmed', { timeout: 10000 })
      await expect(device.locator('code')).toHaveText(original)
    }
    await page.screenshot({ path: info.outputPath('confirmed-mobile.png'), fullPage: true })
    await other.screenshot({ path: info.outputPath('confirmed-desktop.png') })
    await page.getByRole('link', { name: 'Workshops', exact: true }).click()
    await expect(page.getByRole('button', { name: /Introduction to pottery/ })).toContainText('0 seats left')
    expect([...problems, ...secondProblems]).toEqual([])
  } finally {
    await other.close()
  }
})

test('two participants request the last seat and keep distinct receipts', async ({ page, browser }, info) => {
  const other = await browser.newPage()
  const people = [page, other]
  const problems = people.map(p => monitor(p))
  try {
    await Promise.all(people.map(async (p, i) => {
      await signIn(p, i ? 'participant-b' : 'participant-a')
      await p.goto('/')
      const workshop = p.getByRole('button', { name: /Glazing techniques/ })
      await workshop.click()
      await expect(workshop).toHaveAttribute('aria-pressed', 'true')
      await expect(workshop).toContainText('1 seat left')
    }))
    await Promise.all(people.map(p => requestSeat(p).click()))
    const ids = await Promise.all(people.map(async p => {
      await expect(status(p)).toHaveText('Pending')
      return p.locator('code').innerText()
    }))
    expect(ids[0]).not.toBe(ids[1])
    await Promise.all([allocate(), allocate()])
    const outcomes = await Promise.all(people.map(async (p, i) => {
      await expect(status(p)).toHaveText(/^(Confirmed|Sold out)$/, { timeout: 10000 })
      await expect(p.locator('code')).toHaveText(ids[i])
      await p.screenshot({ path: info.outputPath(`last-seat-${i}.png`) })
      expect((await p.request.get('/v1/requests/' + ids[1 - i])).status()).toBe(404)
      return status(p).innerText()
    }))
    expect(outcomes.sort()).toEqual(['Confirmed', 'Sold out'])
    await page.getByRole('link', { name: 'Workshops', exact: true }).click()
    await expect(page.getByRole('button', { name: /Glazing techniques/ })).toContainText('0 seats left')
    expect(problems.flat()).toEqual([])
  } finally {
    await other.close()
  }
})

test('a signed-out browser and a stale tab cannot place bookings', async ({ page }) => {
  const problems = monitor(page, ['401', '412'])
  await page.goto('/')
  await expect(page.getByRole('alert')).toContainText('Sign in again')
  await signIn(page, 'participant-b')
  await page.getByRole('button', { name: 'Try again' }).click()
  await expect(requestSeat(page)).toBeVisible()
  await signIn(page, 'participant-a')
  const rejected = page.waitForResponse(r => r.request().method() === 'POST')
  await requestSeat(page).click()
  expect((await rejected).status()).toBe(412)
  await expect(page.getByRole('alert')).toContainText('Sign in again')
  await expect(requestSeat(page)).not.toBeVisible()
  expect(problems).toEqual([])
})

test('blocked storage stops submission before the browser posts', async ({ page }) => {
  const problems = monitor(page)
  await signIn(page, 'participant-b')
  await page.addInitScript(() => {
    Storage.prototype.setItem = () => { throw new DOMException('Storage denied', 'SecurityError') }
  })
  let posts = 0
  page.on('request', request => { if (request.method() === 'POST') posts++ })
  await page.goto('/')
  await requestSeat(page).click()
  await expect(page.getByRole('alert')).toContainText('No request was sent')
  expect(posts).toBe(0)
  expect(problems).toEqual([])
})

test('an unanswered attempt stays with the right account and workshop', async ({ page }) => {
  const problems = monitor(page, ['503'])
  await signIn(page, 'participant-b')
  const keys: string[] = []
  await page.route('**/v1/requests', async route => {
    if (route.request().method() !== 'POST') return route.continue()
    keys.push(route.request().headers()['idempotency-key'])
    await route.fulfill({ status: 503, headers: { 'Retry-After': '1' }, json: { error: 'temporary failure' } })
  })
  await page.goto('/')
  await requestSeat(page).click()
  const retry = page.getByRole('button', { name: 'Check my request' })
  await expect(retry).toBeVisible()
  await page.getByRole('button', { name: /Glazing techniques/ }).click()
  await expect(retry).not.toBeVisible()
  await signIn(page, 'participant-a')
  await page.reload()
  await expect(page.getByRole('button', { name: /Introduction to pottery/ })).toBeVisible()
  await expect(retry).not.toBeVisible()
  await signIn(page, 'participant-b')
  await page.reload()
  const repeated = page.waitForResponse(r => r.request().method() === 'POST')
  await retry.click()
  expect((await repeated).status()).toBe(503)
  expect(keys[0]).toBeTruthy()
  expect(keys).toEqual([keys[0], keys[0]])
  expect(problems).toEqual([])
})
