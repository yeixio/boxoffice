import { describe, expect, it } from 'vitest'
import { metaTone } from './Scores'

describe('scores', () => {
  it("colours a Metascore as Metacritic does", () => {
    expect(metaTone(61)).toContain('#00ce7a')
    expect(metaTone(60)).toContain('#ffbd3f')
    expect(metaTone(40)).toContain('#ffbd3f')
    expect(metaTone(39)).toContain('#ff6874')
  })
})
