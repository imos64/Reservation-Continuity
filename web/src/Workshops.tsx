import { useRef, useState } from 'react'
import { ApiError, savedAttempt, sessionChanged, StorageError, submit } from './api'
import type { Account, Receipt, Workshop } from './api'
import { datePart, dateTime, Icon, receiptLink, startTime } from './shared'

function WorkshopRow({ workshop, selected, choose }: {
  workshop: Workshop
  selected: boolean
  choose: () => void
}) {
  const { title, remaining, starts_at: date } = workshop
  return (
    <button type="button" className="workshop" aria-pressed={selected} onClick={choose}>
      <span className="date">
        <span>{datePart(date, { month: 'short' })}</span>
        {datePart(date, { day: 'numeric' })}
      </span>
      <span className="details">
        <strong>{title}</strong>
        <time dateTime={date}>
          <Icon name="clock" /> {datePart(date, { weekday: 'long' })}, {startTime(date)}
        </time>
        <span className={'availability' + (remaining ? '' : ' full')}>
          {remaining === 1 ? '1 seat left' : `${remaining} seats left`}
        </span>
      </span>
      <span className="choice">{selected && <Icon name="check" />}</span>
    </button>
  )
}

function Selection({ workshop, account, onReceipt, onSessionChange }: {
  workshop: Workshop
  account: Account
  onReceipt: (receipt: Receipt) => void
  onSessionChange: () => void
}) {
  const { scope, receipts } = account
  const existing = receipts.find(r => r.session_id === workshop.id)
  const [retry, setRetry] = useState(() => !!savedAttempt(scope, workshop.id))
  const [message, setMessage] = useState('')
  const [busy, setBusy] = useState(false)
  const submitting = useRef(false)

  async function book() {
    if (submitting.current) return
    submitting.current = true
    setBusy(true)
    setMessage('')
    try {
      onReceipt(await submit(scope, workshop.id))
    } catch (error) {
      if (sessionChanged(error)) {
        onSessionChange()
      } else if (error instanceof StorageError) {
        setMessage('Allow site storage to save your request key. No request was sent.')
      } else if (error instanceof ApiError && [400, 404, 409].includes(error.status)) {
        setMessage('This request could not be matched. Refresh workshops or open My reservations.')
      } else {
        setRetry(true)
      }
    } finally {
      submitting.current = false
      setBusy(false)
    }
  }

  return (
    <aside className="stub" aria-label="Your selection">
      <h2>Your selection</h2>
      <strong>{workshop.title}</strong>
      <time dateTime={workshop.starts_at}>{dateTime(workshop.starts_at)}</time>
      <div className="perforation" />
      <p className="hint" role="status">
        <Icon name="info" />
        {retry
          ? 'Your request may have reached us. Check it with the original request key.'
          : 'Your seat is secured only when your receipt says Confirmed.'}
      </p>
      {message && <p role="alert">{message}</p>}
      {existing && !retry ? (
        <a className="primary" href={receiptLink(existing.id)}>View receipt <Icon name="arrow" /></a>
      ) : (
        <button type="button" className="primary" disabled={busy} onClick={book}>
          {busy ? 'Checking…' : retry ? 'Check my request' : 'Request a seat'} <Icon name="arrow" />
        </button>
      )}
    </aside>
  )
}

type WorkshopProps = {
  account: Account
  refresh: () => void
  onReceipt: (receipt: Receipt) => void
  onSessionChange: () => void
}

export function Workshops({ account, refresh, onReceipt, onSessionChange }: WorkshopProps) {
  const { workshops, scope } = account
  const [selected, select] = useState(() => workshops.find(w => savedAttempt(scope, w.id))?.id)
  const current = workshops.find(w => w.id === selected) ?? workshops[0]
  return (
    <>
      <h1>Workshops</h1>
      <p className="intro">Choose a workshop to request a seat.</p>
      <div className="layout">
        <section aria-label="Workshop availability">
          <div className="list-heading">
            <h2>Upcoming</h2>
            <button type="button" onClick={refresh}>Refresh <Icon name="refresh" /></button>
          </div>
          {workshops.map(w => (
            <WorkshopRow key={w.id} workshop={w} selected={w.id === current.id} choose={() => select(w.id)} />
          ))}
          {!current && <p>No workshops are scheduled.</p>}
        </section>
        {current && <Selection key={current.id} account={account} workshop={current}
          onReceipt={onReceipt} onSessionChange={onSessionChange} />}
      </div>
    </>
  )
}
