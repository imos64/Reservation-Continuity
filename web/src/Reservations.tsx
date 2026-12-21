import { useEffect, useState } from 'react'
import { ApiError, readReceipt, sessionChanged } from './api'
import type { Account, Receipt } from './api'
import { dateTime, Icon, receiptLink, Status } from './shared'

export function Reservations({ account }: { account: Account }) {
  const titles = new Map(account.workshops.map(w => [w.id, w.title]))
  return (
    <>
      <h1>My reservations</h1>
      <div className="history">
        {account.receipts.map(receipt => (
          <a key={receipt.id} href={receiptLink(receipt.id)}>
            <div>
              <strong>{titles.get(receipt.session_id) ?? receipt.session_id}</strong>
              <time dateTime={receipt.accepted_at}>Accepted {dateTime(receipt.accepted_at)}</time>
            </div>
            <Status state={receipt.state} />
            <Icon name="arrow" />
          </a>
        ))}
        {!account.receipts.length && <p>You have no reservations yet. <a href="#workshops">Browse workshops</a></p>}
      </div>
    </>
  )
}

const explanation = {
  pending: 'Your request was received. We’ll check for a decision automatically.',
  confirmed: 'Your seat is secured.',
  sold_out: 'No seats remained when your request was processed.',
}

export function ReceiptView({ id, initial, account, onSessionChange }: {
  initial?: Receipt
  id: string
  account: Account
  onSessionChange: () => void
}) {
  const [receipt, setReceipt] = useState<Receipt | undefined>(() => initial ?? account.receipts.find(r => r.id === id))
  const [error, setError] = useState('')

  useEffect(() => {
    const controller = new AbortController()
    let timer: number
    async function check() {
      try {
        const latest = await readReceipt(id, account.scope, controller.signal)
        if (controller.signal.aborted) return
        setReceipt(latest)
        setError('')
        if (latest.state !== 'pending') return
      } catch (err) {
        if (controller.signal.aborted) return
        if (sessionChanged(err)) return onSessionChange()
        if (err instanceof ApiError && err.status === 404) {
          setReceipt(undefined)
          setError('Receipt not found.')
          return
        }
        setError('We couldn’t refresh this receipt. Checking again shortly.')
      }
      timer = window.setTimeout(check, 2000)
    }
    void check()
    return () => {
      controller.abort()
      window.clearTimeout(timer)
    }
  }, [id, account.scope, onSessionChange])

  const workshop = account.workshops.find(w => w.id === receipt?.session_id)
  return (
    <>
      <h1>Booking receipt</h1>
      <section className="stub receipt" aria-label="Booking receipt">
        <div aria-live="polite">
          {receipt && <><Status state={receipt.state} /><p>{explanation[receipt.state]}</p></>}
          {!receipt && !error && <p>Checking your receipt…</p>}
          {error && <p role="alert">{error}</p>}
        </div>
        {receipt && <>
          <div className="perforation" />
          <h2>{workshop?.title ?? receipt.session_id}</h2>
          {workshop && <time dateTime={workshop.starts_at}>{dateTime(workshop.starts_at)}</time>}
          <dl>
            <dt>Receipt ID</dt><dd><code>{receipt.id}</code></dd>
            <dt>Accepted</dt><dd><time dateTime={receipt.accepted_at}>{dateTime(receipt.accepted_at)}</time></dd>
          </dl>
        </>}
      </section>
    </>
  )
}
