import type { ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Trans, useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { get, type DiscoverKind, type Scores as ScoresData } from './api'
import { decimal } from './format'
import { formatLocale } from './i18n'

// Scores shows what critics and audiences gave a movie or show: IMDb's
// users' rating, Rotten Tomatoes' Tomatometer and Metacritic's Metascore
// (from OMDb, with a key), and TMDB's own. Each leads to the title on
// that site. Without an OMDb key it says where to add one.

// Brand names, the same in every language.
const brands = { metacritic: 'Metacritic' }

/** metaTone is Metacritic's own colour for a Metascore: green from 61, yellow from 40, else red. */
export function metaTone(score: number): string {
  if (score >= 61) return 'bg-[#00ce7a] text-black'
  if (score >= 40) return 'bg-[#ffbd3f] text-black'
  return 'bg-[#ff6874] text-black'
}

function Chip({ href, label, title, children }: { href?: string; label: ReactNode; title: string; children: ReactNode }) {
  const body = (
    <>
      <span className="flex items-center">{label}</span>
      <span className="font-semibold tabular-nums">{children}</span>
    </>
  )
  const cls = 'flex h-8 items-center gap-2 rounded-lg border border-line px-2 text-sm'
  return (
    <li title={title}>
      {href ? (
        <a href={href} target="_blank" rel="noreferrer" className={`${cls} transition hover:ring-2 hover:ring-marquee`}>
          {body}
        </a>
      ) : (
        <span className={cls}>{body}</span>
      )}
    </li>
  )
}

export function Scores({ kind, tmdbId, className = '' }: { kind: DiscoverKind; tmdbId: number; className?: string }) {
  const { t } = useTranslation()
  const q = useQuery({
    queryKey: ['scores', kind, tmdbId],
    queryFn: () => get<ScoresData>(`/discover/scores/${kind}/${tmdbId}`),
    staleTime: 60 * 60_000,
  })
  const s = q.data
  if (!s) return null
  const votes = s.imdbVotes ? new Intl.NumberFormat(formatLocale(), { notation: 'compact' }).format(s.imdbVotes) : ''
  const any = !!(s.imdb || s.rottenTomatoes || s.metacritic || s.tmdb)
  if (!any && !s.needsKey) return null
  return (
    <section aria-label={t('scores.title')} className={className}>
      {any && (
        <ul className="flex flex-wrap gap-2">
          {s.imdb ? (
            <Chip href={s.links.imdb} title={votes ? t('scores.imdbVotes', { votes }) : t('scores.imdb')} label={<span className="rounded bg-[#f5c518] px-1 text-xs font-black text-black">IMDb</span>}>
              {decimal(s.imdb)}
              <span className="font-normal text-muted">/10</span>
            </Chip>
          ) : null}
          {s.rottenTomatoes ? (
            <Chip href={s.links.rottenTomatoes} title={t('scores.tomatometer')} label={<span aria-hidden>🍅</span>}>
              {s.rottenTomatoes}%<span className="sr-only"> {t('scores.rottenTomatoes')}</span>
            </Chip>
          ) : null}
          {s.metacritic ? (
            <Chip href={s.links.metacritic} title={t('scores.metascore')} label={<span className="text-xs font-semibold">{brands.metacritic}</span>}>
              <span className={`inline-flex size-6 items-center justify-center rounded ${metaTone(s.metacritic)}`}>{s.metacritic}</span>
            </Chip>
          ) : null}
          {s.tmdb ? (
            <Chip href={s.links.tmdb} title={t('scores.tmdb')} label={<span className="rounded bg-[#032541] px-1 text-xs font-bold text-[#90cea1]">TMDB</span>}>
              {decimal(s.tmdb)}
              <span className="font-normal text-muted">/10</span>
            </Chip>
          ) : null}
        </ul>
      )}
      {s.needsKey && (
        <p className="mt-2 text-xs text-muted">
          <Trans i18nKey="scores.needsKey" components={{ link: <Link className="font-medium text-marquee hover:underline" to="/settings?tab=connections#omdb" /> }} />
        </p>
      )}
      {s.problem && <p className="mt-2 text-xs text-muted">{t('scores.problem')}</p>}
    </section>
  )
}
