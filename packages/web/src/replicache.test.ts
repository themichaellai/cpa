import { describe, expect, test } from 'bun:test';

import { FrontendDay, mutators } from './replicache';
import { fakeWriteTransaction } from './testing/fakeWriteTransaction';
import type { IsoDate } from './time';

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

/** A fake transaction over the given days. */
const fakeTx = (days: FrontendDay[]) => {
  const store = new Map<string, unknown>(days.map((d) => [`day/${d.id}`, d]));
  const tx = fakeWriteTransaction(store);
  const get = (id: string) => store.get(`day/${id}`) as FrontendDay;
  const poopIds = (id: string) => get(id).poops.map((p) => p.id);
  return { tx, poopIds, store: get };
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

describe('setPoop', () => {
  const time = '2024-09-05T10:00:00+08:00[Asia/Taipei]';

  test('updates a poop in the given day', async () => {
    const { tx, store } = fakeTx([day('a', ['p1'])]);
    await mutators.setPoop(tx, {
      id: 'a',
      date: '2024-09-05' as IsoDate,
      poopId: 'p1',
      time,
      onRun: true,
    });
    expect(store('a').poops).toEqual([
      { id: 'p1', time, run: { timeIntoRunMinutes: 0 } },
    ]);
  });

  // Known bug, found by replicache.property.test.ts. This client added p1
  // under its own day ID "b", then another device's day "a" for the same date
  // reached the server first. On the next pull Replicache replays the pending
  // addPoop, which lands in "a" (it finds the day by date), but the pending
  // setPoop looks only at "day/b" and does nothing. The server finds the day
  // by date and applies the edit, so the screen shows the old time and run
  // until the server acknowledges the setPoop. setPoop should find the day by
  // date, as the server does (or by the poop, as removePoop does).
  test.todo(
    "updates a poop that ended up under another client's day",
    async () => {
      const { tx, store } = fakeTx([day('a', ['p1'])]);
      await mutators.setPoop(tx, {
        id: 'b',
        date: '2024-09-05' as IsoDate,
        poopId: 'p1',
        time,
        onRun: true,
      });
      expect(store('a').poops).toEqual([
        { id: 'p1', time, run: { timeIntoRunMinutes: 0 } },
      ]);
    },
  );
});
