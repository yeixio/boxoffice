import { describe, expect, it } from 'vitest'
import { rel, renameShown, type RenameTitle } from './Rename'

const title = (id: string, kind: 'movie' | 'series', name: string): RenameTitle => ({ id, title: { kind, id: 1, name }, root: '/media', moves: [] })

describe('rename page', () => {
  const plan = [title('movie-1', 'movie', 'The Matrix'), title('series-2', 'series', 'Lost'), title('movie-3', 'movie', 'Matrix Reloaded')]
  it('shows titles of a kind with every word searched for', () => {
    expect(renameShown(plan, 'all', '').map((t) => t.id)).toEqual(['movie-1', 'series-2', 'movie-3'])
    expect(renameShown(plan, 'series', '').map((t) => t.id)).toEqual(['series-2'])
    expect(renameShown(plan, 'movie', 'matrix the').map((t) => t.id)).toEqual(['movie-1'])
  })
  it('shows paths inside their library folder', () => {
    expect(rel('/media/movies', '/media/movies/Heat (1995)/Heat (1995).mkv')).toBe('Heat (1995)/Heat (1995).mkv')
    expect(rel('/media/movies', '/elsewhere/x.mkv')).toBe('/elsewhere/x.mkv')
  })
})
