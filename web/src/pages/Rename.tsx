import { useEffect, useMemo, useRef, useState } from 'react'
import { Trans, useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowRight, ChevronDown, ChevronRight, FilePen, RefreshCw, Undo2 } from 'lucide-react'
import { get, post } from '../api'
import { Badge, Button, Card, ErrorNote, Heading, Input, Spinner } from '../ui'

// What renaming the library to Plex's naming rules would change (see
// internal/problems/rename.go).
type Move = { from: string; to: string; folder?: boolean }
export type RenameTitle = {
  id: string
  title: { kind: 'movie' | 'series'; id: number; name: string; year?: number }
  root: string
  moves: Move[]
  blocked?: 'read_only' | 'moving' | 'same_name'
}
export type RenamePlan = { titles: RenameTitle[]; named: number; locked: number; files: number }
export type RenameState = {
  running: boolean
  done: number
  total: number
  fixes: { id: number; title: string }[]
  failed: { title: string; error: string }[]
  waiting: number
  deciding: boolean
}

const page = 50

// Names as Plex's guides write them; file names aren't translated.
const examples = [
  'Movies/Heat (1995)/Heat (1995).mkv',
  'Movies/Blade Runner (1982)/Blade Runner (1982) {edition-Final Cut}.mkv',
  'TV/Lost (2004)/Season 01/Lost (2004) - S01E01-E02 - Pilot.mkv',
  'TV/Lost (2004)/Specials/Lost (2004) - S00E01 - Destination Lost.mkv',
]

// rel shows a path inside its library folder.
export const rel = (root: string, path: string) => (path.startsWith(root + '/') ? path.slice(root.length + 1) : path)

// renameShown says which titles of a plan the page shows: those of a
// kind, whose name has the words searched for.
export function renameShown(plan: RenameTitle[], kind: 'all' | 'movie' | 'series', search: string) {
  const words = search.toLowerCase().split(/\s+/).filter(Boolean)
  return plan.filter((rt) => (kind === 'all' || rt.title.kind === kind) && words.every((w) => rt.title.name.toLowerCase().includes(w)))
}

function useRenameState() {
  return useQuery({
    queryKey: ['renames'],
    queryFn: () => get<RenameState>('/renames'),
    refetchInterval: (q) => (q.state.data?.running || q.state.data?.deciding ? 1500 : false),
  })
}

export function Rename() {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const state = useRenameState()
  const plan = useQuery({ queryKey: ['renames', 'plan'], queryFn: () => get<RenamePlan>('/renames/plan') })
  const [kind, setKind] = useState<'all' | 'movie' | 'series'>('all')
  const [search, setSearch] = useState('')
  const [left, setLeft] = useState<Set<string>>(new Set())
  const [open, setOpen] = useState<Set<string>>(new Set())
  const [more, setMore] = useState(1)
  const titles = plan.data?.titles ?? []
  const shown = useMemo(() => renameShown(titles, kind, search), [titles, kind, search])
  const picked = titles.filter((rt) => !rt.blocked && !left.has(rt.id))
  const rename = useMutation({
    mutationFn: () => post<RenameState>('/renames', { ids: picked.map((rt) => rt.id) }),
    onSuccess: (s) => {
      qc.setQueryData(['renames'], s)
      setLeft(new Set())
    },
  })
  const running = !!state.data?.running
  // Once a rename, or putting one back, is through, the plan is worked
  // out again.
  const busy = running || !!state.data?.deciding
  const was = useRef(busy)
  useEffect(() => {
    if (was.current && !busy) {
      plan.refetch()
      qc.invalidateQueries({ queryKey: ['movies'] })
      qc.invalidateQueries({ queryKey: ['series'] })
    }
    was.current = busy
  }, [busy, plan, qc])
  const toggle = (set: Set<string>, id: string) => {
    const next = new Set(set)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    return next
  }
  const pickShown = (on: boolean) => {
    const next = new Set(left)
    for (const rt of shown) {
      if (on) next.delete(rt.id)
      else next.add(rt.id)
    }
    setLeft(next)
  }

  return (
    <>
      <Heading
        title={t('rename.title')}
        sub={t('rename.sub')}
        actions={
          <Button busy={plan.isFetching} disabled={running} onClick={() => plan.refetch()}>
            <RefreshCw className="size-4" aria-hidden /> {t('rename.planAgain')}
          </Button>
        }
      />
      <div className="flex flex-col gap-6">
        <Card>
          <h2 className="mb-1 font-display text-lg font-semibold">{t('rename.rules')}</h2>
          <ul className="mb-2 list-disc ps-5 text-sm text-muted">
            {examples.map((e) => (
              <li key={e}>
                <code className="break-all">{e}</code>
              </li>
            ))}
          </ul>
          <p className="text-sm text-muted">
            <Trans
              i18nKey="rename.rulesSub"
              components={{ a: <a className="underline" href="https://support.plex.tv/articles/naming-and-organizing-your-movie-media-files/" target="_blank" rel="noreferrer" />, b: <a className="underline" href="https://support.plex.tv/articles/naming-and-organizing-your-tv-show-files/" target="_blank" rel="noreferrer" /> }}
            />
          </p>
        </Card>
        <Last />
        {plan.isPending ? (
          <Spinner label={t('rename.planning')} />
        ) : plan.isError ? (
          <ErrorNote error={plan.error} />
        ) : (
          <Card>
            <div className="mb-3 flex flex-wrap items-center gap-2 text-sm">
              <Badge tone={titles.length ? 'gold' : 'ok'}>{t('rename.toRename', { count: titles.length })}</Badge>
              <Badge>{t('rename.files', { count: plan.data.files })}</Badge>
              <Badge tone="ok">{t('rename.named', { count: plan.data.named })}</Badge>
              {plan.data.locked > 0 && <Badge>{t('rename.locked', { count: plan.data.locked })}</Badge>}
            </div>
            {titles.length === 0 ? (
              <p className="text-sm text-muted">{t('rename.none')}</p>
            ) : (
              <>
                <div className="mb-3 flex flex-wrap items-center gap-2">
                  {(['all', 'movie', 'series'] as const).map((k) => (
                    <button
                      key={k}
                      onClick={() => (setKind(k), setMore(1))}
                      aria-pressed={kind === k}
                      className={`rounded-full border px-3 py-1 text-sm ${kind === k ? 'border-marquee bg-marquee/15 font-medium' : 'border-line'}`}
                    >
                      {t(`rename.kind.${k}`)}
                    </button>
                  ))}
                  <Input className="max-w-xs" value={search} placeholder={t('rename.search')} aria-label={t('rename.search')} onChange={(e) => (setSearch(e.target.value), setMore(1))} />
                  <Button variant="ghost" onClick={() => pickShown(true)}>
                    {t('rename.pickAll')}
                  </Button>
                  <Button variant="ghost" onClick={() => pickShown(false)}>
                    {t('rename.pickNone')}
                  </Button>
                </div>
                <ul className="flex flex-col divide-y divide-line text-sm">
                  {shown.slice(0, more * page).map((rt) => {
                    const isOpen = open.has(rt.id)
                    return (
                      <li key={rt.id} className="py-2">
                        <div className="flex flex-wrap items-center gap-2">
                          <input
                            type="checkbox"
                            className="size-4"
                            disabled={!!rt.blocked || running}
                            checked={!rt.blocked && !left.has(rt.id)}
                            onChange={() => setLeft(toggle(left, rt.id))}
                            aria-label={t('rename.pick', { name: rt.title.name })}
                          />
                          <button className="flex min-w-0 flex-1 items-center gap-1 text-start" onClick={() => setOpen(toggle(open, rt.id))} aria-expanded={isOpen}>
                            {isOpen ? <ChevronDown className="size-4 shrink-0" aria-hidden /> : <ChevronRight className="size-4 shrink-0" aria-hidden />}
                            <span className="font-medium">
                              {rt.title.name}
                              {rt.title.year ? ` (${rt.title.year})` : ''}
                            </span>
                            <span className="text-muted">· {t('rename.changes', { count: rt.moves.length })}</span>
                          </button>
                          {rt.blocked && <Badge tone="bad">{t(`rename.blocked.${rt.blocked === 'read_only' ? 'readOnly' : rt.blocked === 'same_name' ? 'sameName' : 'moving'}`)}</Badge>}
                          <Link className="text-xs text-muted underline" to={`/${rt.title.kind === 'movie' ? 'movies' : 'shows'}/${rt.title.id}`}>
                            {t('rename.open')}
                          </Link>
                        </div>
                        {isOpen && (
                          <ul className="mt-2 flex flex-col gap-1.5 ps-6">
                            {rt.moves.map((m) => (
                              <li key={m.to} className="break-all">
                                <span className="text-muted line-through decoration-muted/50">{rel(rt.root, m.from)}</span>
                                <ArrowRight className="mx-1 inline size-3.5 rtl:rotate-180" aria-hidden />
                                <span>{rel(rt.root, m.to)}</span>
                                {m.folder && <span className="ms-1 text-xs text-muted">({t('rename.folder')})</span>}
                              </li>
                            ))}
                          </ul>
                        )}
                      </li>
                    )
                  })}
                </ul>
                {shown.length > more * page && (
                  <Button variant="ghost" className="mt-2" onClick={() => setMore(more + 1)}>
                    {t('rename.more', { count: shown.length - more * page })}
                  </Button>
                )}
                <div className="mt-4 flex flex-wrap items-center gap-3 border-t border-line pt-4">
                  <Button variant="primary" busy={rename.isPending} disabled={picked.length === 0 || running} onClick={() => rename.mutate()}>
                    <FilePen className="size-4" aria-hidden /> {t('rename.go', { count: picked.length })}
                  </Button>
                  <span className="text-sm text-muted">{t('rename.goSub')}</span>
                </div>
                <ErrorNote error={rename.error} />
              </>
            )}
          </Card>
        )}
      </div>
    </>
  )
}

// Last is the last rename: how far it's got, what couldn't be renamed,
// and putting it all back, or keeping the new names.
function Last() {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const state = useRenameState()
  const s = state.data
  const decide = useMutation({
    mutationFn: (action: 'put_back' | 'delete') => post('/problems/fixes/decide', { ids: s!.fixes.map((f) => f.id), action, expectSize: 0 }),
    // Putting back runs in the background, a title at a time.
    onSuccess: () => qc.invalidateQueries({ queryKey: ['renames'] }),
  })
  if (!s || (s.total === 0 && s.fixes.length === 0)) return null
  return (
    <Card>
      <h2 className="mb-2 font-display text-lg font-semibold">{t('rename.last')}</h2>
      {s.running ? (
        <div>
          <p className="mb-2 text-sm">{t('rename.running', { done: s.done, total: s.total })}</p>
          <div className="h-2 overflow-hidden rounded-full bg-line" role="progressbar" aria-valuemin={0} aria-valuemax={s.total} aria-valuenow={s.done}>
            <div className="h-full bg-marquee transition-all" style={{ width: `${s.total ? (100 * s.done) / s.total : 0}%` }} />
          </div>
        </div>
      ) : (
        <p className="text-sm">{t('rename.renamed', { count: s.fixes.length })}</p>
      )}
      {s.failed.length > 0 && (
        <details className="mt-2 text-sm">
          <summary className="cursor-pointer text-bad">{t('rename.failed', { count: s.failed.length })}</summary>
          <ul className="mt-1 flex flex-col gap-1 ps-4">
            {s.failed.map((f) => (
              <li key={f.title}>
                <span className="font-medium">{f.title}</span>: <span className="text-muted">{f.error}</span>
              </li>
            ))}
          </ul>
        </details>
      )}
      {s.deciding && <p className="mt-2 text-sm text-muted">{t('rename.deciding')}</p>}
      {!s.running && !s.deciding && s.waiting > 0 && (
        <div className="mt-3 flex flex-wrap items-center gap-2">
          <Button busy={decide.isPending && decide.variables === 'put_back'} onClick={() => decide.mutate('put_back')}>
            <Undo2 className="size-4" aria-hidden /> {t('rename.putBack', { count: s.waiting })}
          </Button>
          <Button variant="ghost" busy={decide.isPending && decide.variables === 'delete'} onClick={() => decide.mutate('delete')}>
            {t('rename.keep')}
          </Button>
          <span className="text-sm text-muted">{t('rename.keepSub')}</span>
        </div>
      )}
      <ErrorNote error={decide.error} />
    </Card>
  )
}

// RenameCard sits with the library settings and leads to the page.
export function RenameCard() {
  const { t } = useTranslation()
  return (
    <Card>
      <h2 className="mb-1 font-display text-lg font-semibold">{t('rename.title')}</h2>
      <p className="mb-4 text-sm text-muted">{t('rename.cardSub')}</p>
      <Link to="/rename" className="inline-flex items-center gap-2 rounded-md border border-line bg-card px-3.5 py-2 text-sm font-medium hover:border-ink/40">
        <FilePen className="size-4" aria-hidden /> {t('rename.openPage')}
      </Link>
    </Card>
  )
}
