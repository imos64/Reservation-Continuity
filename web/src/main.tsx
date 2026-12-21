import { useCallback, useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { loadAccount, sessionChanged } from './api'
import type { Account, Receipt } from './api'
import { Workshops } from './Workshops'
import { ReceiptView, Reservations } from './Reservations'
import { Icon, receiptLink } from './shared'
import './styles.css'

function App() {
  const [page, setPage] = useState<{ hash: string; receipt?: Receipt }>({ hash: window.location.hash })
  const route = page.hash
  const [account, setAccount] = useState<Account>()
  const [error, setError] = useState('')
  const receiptID = route.match(/^#receipt\/([0-9a-f-]{36})$/i)?.[1]
  const history = route === '#reservations' || !!receiptID

  const onSessionChange = useCallback(() => {
    setAccount(undefined)
    setError('Sign in again to view your workshops and reservations.')
  }, [])
  const refresh = () => setPage({ hash: window.location.hash })

  function openReceipt(receipt: Receipt) {
    if (window.location.hash !== route) return
    const hash = receiptLink(receipt.id)
    window.history.pushState(null, '', hash)
    setPage({ hash, receipt })
    window.scrollTo(0, 0)
  }

  useEffect(() => {
    function navigate() {
      setPage({ hash: window.location.hash })
      setAccount(undefined)
      window.scrollTo(0, 0)
    }
    window.addEventListener('hashchange', navigate)
    return () => window.removeEventListener('hashchange', navigate)
  }, [])

  useEffect(() => {
    setError('')
    // A successful POST already returned the receipt. Show it even if the
    // next read fails. Direct links and reloads verify the session afresh.
    if (page.receipt) return
    const controller = new AbortController()
    loadAccount(controller.signal).then(result => {
      if (!controller.signal.aborted) setAccount(result)
    }).catch(err => {
      if (controller.signal.aborted) return
      if (sessionChanged(err)) return onSessionChange()
      setError('We couldn’t load the latest booking information.')
    })
    return () => controller.abort()
  }, [page, onSessionChange])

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
          ? <ReceiptView initial={page.receipt} account={account} id={receiptID} onSessionChange={onSessionChange} />
          : history
            ? <Reservations account={account} />
            : <Workshops key={account.scope} account={account} refresh={refresh}
                onReceipt={openReceipt}
                onSessionChange={onSessionChange} />
        )}
      </main>
    </>
  )
}

createRoot(document.getElementById('root')!).render(<App />)
