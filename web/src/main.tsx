import { useCallback, useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { loadAccount, sessionChanged } from './api'
import type { Account } from './api'
import { Workshops } from './Workshops'
import { ReceiptView, Reservations } from './Reservations'
import { Icon, receiptLink } from './shared'
import './styles.css'

function App() {
  const [route, setRoute] = useState(window.location.hash)
  const [revision, setRevision] = useState(0)
  const [account, setAccount] = useState<Account>()
  const [error, setError] = useState('')
  const receiptID = route.match(/^#receipt\/([0-9a-f-]{36})$/i)?.[1]
  const history = route === '#reservations' || !!receiptID

  const onSessionChange = useCallback(() => {
    setAccount(undefined)
    setError('Sign in again to view your workshops and reservations.')
  }, [])
  const refresh = () => setRevision(v => v + 1)

  useEffect(() => {
    function navigate() {
      setRoute(window.location.hash)
      setAccount(undefined)
      window.scrollTo(0, 0)
    }
    window.addEventListener('hashchange', navigate)
    return () => window.removeEventListener('hashchange', navigate)
  }, [])

  useEffect(() => {
    const controller = new AbortController()
    setError('')
    loadAccount(controller.signal).then(result => {
      if (!controller.signal.aborted) setAccount(result)
    }).catch(err => {
      if (controller.signal.aborted) return
      if (sessionChanged(err)) return onSessionChange()
      setError('We couldn’t load the latest booking information.')
    })
    return () => controller.abort()
  }, [route, revision, onSessionChange])

  return (
    <>
      <header>
        <div className="wrap topbar">
          <a href="#workshops" className="brand"><Icon name="ticket" />Reservation Continuity</a>
          <nav aria-label="Participant">
            <a href="#workshops" aria-current={!history ? 'page' : undefined}><Icon name="calendar" />Workshops</a>
            <a href="#reservations" aria-current={history ? 'page' : undefined}><Icon name="ticket" />My reservations</a>
          </nav>
        </div>
      </header>
      <main className="wrap">
        {error && <p role="alert">{error} <button onClick={refresh}>Try again</button></p>}
        {!account && !error && <p role="status">Loading…</p>}
        {account && (receiptID
          ? <ReceiptView account={account} id={receiptID} onSessionChange={onSessionChange} />
          : history
            ? <Reservations account={account} />
            : <Workshops key={account.scope} account={account} refresh={refresh}
                onReceipt={receipt => { window.location.hash = receiptLink(receipt.id) }}
                onSessionChange={onSessionChange} />
        )}
      </main>
    </>
  )
}

createRoot(document.getElementById('root')!).render(<App />)
