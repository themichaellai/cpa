import { describe, expect, test } from 'bun:test';
import type { WriteTransaction } from 'replicache';

import { FrontendDay, mutators } from './replicache';

const day = (id: string, poopIds: string[]): FrontendDay => ({
  id,
  date: '2024-09-05',
  coffee: null,
  dinner: null,
  wakeUp: null,
  poops: poopIds.map((poopId) => ({
    id: poopId,
    time: '2024-09-05T09:49:41.952+08:00[Asia/Taipei]',
    run: null,
  })),
  comment: null,
});

/** A fake transaction over a plain map: just get, set and scan by prefix. */
const fakeTx = (days: FrontendDay[]) => {
  const store = new Map<string, unknown>(days.map((d) => [`day/${d.id}`, d]));
  const tx = {
    get: async (key: string) => store.get(key),
    set: async (key: string, value: unknown) => {
      store.set(key, value);
    },
    scan: ({ prefix }: { prefix: string }) => ({
      entries: () => ({
        toArray: async () =>
          [...store.entries()].filter(([key]) => key.startsWith(prefix)),
      }),
    }),
  } as unknown as WriteTransaction;
  const poopIds = (id: string) =>
    (store.get(`day/${id}`) as FrontendDay).poops.map((p) => p.id);
  return { tx, poopIds };
};

describe('removePoop', () => {
  test('removes a poop from the given day', async () => {
    const { tx, poopIds } = fakeTx([day('a', ['p1', 'p2'])]);
    await mutators.removePoop(tx, { id: 'a', poopId: 'p1' });
    expect(poopIds('a')).toEqual(['p2']);
  });

  test("removes a poop that ended up under another client's day", async () => {
    // This client made up day ID "b" for the date, but the server kept "a".
    const { tx, poopIds } = fakeTx([day('a', ['p1', 'p2'])]);
    await mutators.removePoop(tx, { id: 'b', poopId: 'p1' });
    expect(poopIds('a')).toEqual(['p2']);
  });

  test('looks past a day at the given ID that lacks the poop', async () => {
    const { tx, poopIds } = fakeTx([day('a', ['p1']), day('b', ['p2'])]);
    await mutators.removePoop(tx, { id: 'b', poopId: 'p1' });
    expect(poopIds('a')).toEqual([]);
    expect(poopIds('b')).toEqual(['p2']);
  });

  test('does nothing for an unknown poop', async () => {
    const { tx, poopIds } = fakeTx([day('a', ['p1'])]);
    await mutators.removePoop(tx, { id: 'a', poopId: 'nope' });
    expect(poopIds('a')).toEqual(['p1']);
  });
});
