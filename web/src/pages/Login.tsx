import { useState } from 'react'
import type { FormEvent } from 'react'
import { useNavigate, useSearchParams } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { Boxes, KeyRound, Loader2 } from 'lucide-react'
import { api, ssoLoginUrl } from '../api/client'
import { qk, useInfo } from '../api/hooks'
import { errorMessage } from '../util'

export function LoginPage() {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [params] = useSearchParams()
  const [error, setError] = useState(params.get('sso_error') ?? '')
  const info = useInfo()
  const sso = info.data?.oidc?.enabled
  const passwordLogin = info.data?.password_login !== false
  const [busy, setBusy] = useState(false)
  const qc = useQueryClient()
  const navigate = useNavigate()

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const user = await api.login(username, password)
      qc.setQueryData(qk.me, user)
      navigate('/')
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="login-wrap">
      <form className="card login-card" onSubmit={submit}>
        <div className="brand login-brand">
          <Boxes size={28} /> Tossbox
        </div>
        <p className="muted">Throwaway devices, on demand.</p>
        {sso && (
          <a className={`btn btn-block ${passwordLogin ? '' : 'btn-primary'}`} href={ssoLoginUrl('/')}>
            <KeyRound size={16} /> {info.data?.oidc?.button_label || 'Sign in with SSO'}
          </a>
        )}
        {sso && passwordLogin && <div className="muted small center">or</div>}
        {passwordLogin && (
          <>
            <label className="field">
              <span className="field-label">Username</span>
              <input autoFocus autoComplete="username" value={username} onChange={(e) => setUsername(e.target.value)} required />
            </label>
            <label className="field">
              <span className="field-label">Password</span>
              <input type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} required />
            </label>
          </>
        )}
        {error && (
          <div className="alert alert-error" role="alert">
            {error}
          </div>
        )}
        {passwordLogin && (
          <button className="btn btn-primary btn-block" disabled={busy}>
            {busy && <Loader2 size={16} className="spin" />} Sign in
          </button>
        )}
      </form>
    </div>
  )
}
