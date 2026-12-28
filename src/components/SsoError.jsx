import Wordmark from './Wordmark.jsx'

// Why W System sent someone back without signing them in. Deliberately a page of
// its own with no automatic retry: redirecting again would loop on a refusal.
const REASONS = {
  access_denied: [
    'You don’t have access to WIT',
    'Your W System account isn’t allowed to open this app. Ask your W System admin for access.',
  ],
  expired: ['That sign-in expired', 'It took too long or was opened twice. Start it again.'],
  unavailable: ['W System can’t be reached', 'Try again in a few minutes.'],
  failed: ['Sign-in didn’t work', 'Try again. If it keeps happening, tell your W System admin.'],
}

export default function SsoError({ reason, onDone }) {
  const [title, message] = REASONS[reason] || REASONS.failed
  return (
    <div className="fixed inset-0 flex items-center justify-center px-6 bg-deck-bg text-white">
      <div className="w-full max-w-md text-center animate-scale-in">
        <Wordmark className="h-8" />
        <h1 className="text-2xl font-black tracking-tight mt-8">{title}</h1>
        <p className="text-sm text-deck-muted mt-2 leading-relaxed">{message}</p>
        <button
          onClick={onDone}
          className="mt-6 w-full px-4 py-2.5 rounded-lg bg-white/10 hover:bg-white/20 text-sm font-bold transition-colors"
        >
          Continue to WIT
        </button>
      </div>
    </div>
  )
}
