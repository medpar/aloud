import { useState } from 'preact/hooks'
import { ApiError, api, problem } from '../api'
import { myZone } from '../format'
import { usePlace } from '../route'
import { useTitle } from '../state'
import { Btn, Input, Note, Wordmark } from '../ui'

const words = {
  login: { title: 'Sign in', button: 'Sign in' },
  signup: { title: 'Set up Vocero', button: 'Create the workspace' },
  join: { title: 'Join the workspace', button: 'Join' },
}

export function Door({ mode, locked }: { mode: keyof typeof words; locked?: boolean }) {
  const place = usePlace()
  const [name, setName] = useState('')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState<unknown>()
  const at = (f: string) => (error instanceof ApiError && error.field === f ? problem(error) : undefined)
  const w = words[mode]
  useTitle(w.title)
  const send = async () => {
    setError(undefined)
    try {
      if (mode === 'login') await api('POST', '/auth/login', { email, password })
      else await api('POST', '/auth/signup', { name, email, password, timezone: myZone, invite: place.path.startsWith('/join/') ? place.path.split('/')[2] : undefined })
      location.assign(mode === 'login' ? location.pathname + location.search : mode === 'signup' ? '/accounts' : '/posts')
    } catch (e) {
      setError(e)
    }
  }
  if (locked) return (
    <main class="door">
      <div>
        <Wordmark />
        <div class="sheet"><h1>Set up Vocero</h1><p>This server is on the internet, so only you should create its first account. Open the setup link that Vocero wrote to its log when it started.</p></div>
      </div>
    </main>
  )
  return (
    <main class="door">
      <div>
        <Wordmark />
        <form class="sheet" onSubmit={(e) => { e.preventDefault(); void send() }}>
          <h1>{w.title}</h1>
          {mode === 'signup' && <p class="soft">You are the first one here, so this account owns the workspace.</p>}
          {!!error && !(error instanceof ApiError && error.field) && <Note kind="bad">{problem(error)}</Note>}
          {mode !== 'login' && <Input label="Your name" value={name} onInput={setName} autocomplete="name" error={at('name')} required autoFocus />}
          <Input label="Email" type="email" value={email} onInput={setEmail} autocomplete="username" error={at('email')} required autoFocus={mode === 'login'} />
          <Input label="Password" type="password" value={password} onInput={setPassword} autocomplete={mode === 'login' ? 'current-password' : 'new-password'} error={at('password')} help={mode === 'login' ? undefined : 'At least 10 characters.'} required />
          <Btn type="submit" main>{w.button}</Btn>
        </form>
      </div>
    </main>
  )
}
