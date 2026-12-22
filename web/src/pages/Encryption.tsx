import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { useQuery } from '@tanstack/react-query'
import { Info, ShieldAlert, ShieldCheck, ShieldQuestion } from 'lucide-react'
import { get } from '../api'
import { Card, ErrorNote, Spinner } from '../ui'

// Settings → System → Post-quantum encryption: whether the HTTPS this page
// came through, the news servers and the indexers agree on a post-quantum
// key exchange. Box Office offers one on every connection; the server
// connects to each place the way its own clients do and says what it
// agreed on (internal/api/encryption.go).

export const encryptionDocs = 'https://github.com/yeixio/boxoffice/blob/main/docs/post-quantum.md'

export type EncryptionCheck = {
  kind: 'current' | 'newsServer' | 'indexer'
  name?: string
  url?: string
  plain?: boolean
  postQuantum: boolean
  keyExchange?: string
  problem?: string
}
export type EncryptionStatus = { state: 'on' | 'partly' | 'off' | 'unknown' | 'none'; checks: EncryptionCheck[] }

export function EncryptionCard() {
  const { t } = useTranslation()
  const q = useQuery({ queryKey: ['encryption'], queryFn: () => get<EncryptionStatus>('/encryption'), staleTime: 60_000 })
  const data = q.data
  const Icon = data?.state === 'on' ? ShieldCheck : data?.state === 'off' || data?.state === 'partly' ? ShieldAlert : ShieldQuestion
  const tone = data?.state === 'on' ? 'text-ok' : data?.state === 'off' || data?.state === 'partly' ? 'text-bad' : 'text-muted'
  const plain = data?.checks.some((c) => c.plain)
  const proxy = data?.checks.some((c) => c.kind === 'current' && c.keyExchange && !c.postQuantum)
  return (
    <Card>
      <h2 className="relative mb-1 flex items-center gap-2 font-display text-lg font-semibold">
        {t('settings.encryption.title')}
        <AboutTip />
      </h2>
      <p className="mb-4 text-sm text-muted">{t('settings.encryption.sub')}</p>
      <ErrorNote error={q.error} />
      {q.isLoading && <Spinner label={t('settings.encryption.checking')} />}
      {data && (
        <div className="flex flex-col gap-3">
          <div className="flex items-start gap-3">
            <Icon className={`mt-0.5 size-5 shrink-0 ${tone}`} aria-hidden />
            <div className="min-w-0 flex-1">
              <span className={`block font-medium ${tone}`}>{t(`settings.encryption.state.${data.state}`)}</span>
              <span className="mt-1 block text-sm text-muted">{t(`settings.encryption.${data.state}`)}</span>
            </div>
          </div>
          {data.checks.length > 0 && (
            <ul className="space-y-2 border-t border-line pt-3 text-sm">
              {data.checks.map((c, i) => (
                <li key={`${c.kind}-${c.url}-${i}`} className="flex flex-wrap items-baseline gap-x-2">
                  <span className="font-medium">{c.name || t(`settings.encryption.kind.${c.kind}`)}</span>
                  {c.name && <span className="text-xs text-muted">{t(`settings.encryption.kind.${c.kind}`)}</span>}
                  {c.url && (
                    <span className="min-w-0 truncate text-muted" dir="ltr">
                      {c.url}
                    </span>
                  )}
                  <span className="ms-auto">
                    {c.plain ? (
                      <span className="text-bad">{t('settings.encryption.plain')}</span>
                    ) : c.keyExchange ? (
                      <span className={c.postQuantum ? 'text-ok' : 'text-bad'}>
                        {t(c.postQuantum ? 'settings.encryption.pq' : 'settings.encryption.classic')}{' '}
                        <span className="text-muted" dir="ltr">
                          ({c.keyExchange})
                        </span>
                      </span>
                    ) : (
                      <span className="text-muted" title={c.problem}>
                        {t('settings.encryption.notChecked')}
                      </span>
                    )}
                  </span>
                </li>
              ))}
            </ul>
          )}
          {plain && <p className="text-sm text-muted">{t('settings.encryption.plainHint')}</p>}
          <a
            className="text-sm text-muted underline hover:text-ink"
            href={encryptionDocs + (proxy ? '#behind-a-reverse-proxy' : '')}
            target="_blank"
            rel="noreferrer"
          >
            {t(proxy ? 'settings.encryption.howTo' : 'settings.encryption.learnMore')}
          </a>
        </div>
      )}
    </Card>
  )
}

// The ⓘ next to the title: what post-quantum encryption means, on hover,
// focus or tap.
function AboutTip() {
  const { t } = useTranslation()
  const id = useId()
  return (
    <span className="group inline-flex">
      <button
        type="button"
        className="rounded-full p-0.5 text-muted hover:text-ink focus-visible:text-ink"
        aria-label={t('settings.encryption.aboutLabel')}
        aria-describedby={id}
      >
        <Info className="size-4" aria-hidden />
      </button>
      <span
        id={id}
        role="tooltip"
        className="pointer-events-none invisible absolute start-0 top-full z-20 mt-2 w-72 max-w-[80vw] rounded-lg border border-line bg-card p-3 font-sans text-sm font-normal leading-relaxed text-muted opacity-0 shadow-lg transition-opacity group-hover:visible group-hover:opacity-100 group-focus-within:visible group-focus-within:opacity-100"
      >
        {t('settings.encryption.about')}
      </span>
    </span>
  )
}
