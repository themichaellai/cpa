/**
 * A property-based (stateful) test that the client's Replicache mutators agree
 * with the server, using Hegel (https://hegel.dev).
 *
 * Replicache runs each mutation on the device first, then the server runs it
 * again. On every pull the device takes the server's snapshot and replays its
 * still-pending mutations on top. So for any snapshot S and pending mutations
 * P, the mutators replaying P on S must give what the server stores after
 * S then P. Otherwise the screen shows something the server never stores.
 *
 * Hegel runs random sequences of the rules below (this device's mutations,
 * other devices' mutations reaching the server, pulls) and checks after every
 * step that the device's store equals a model of the server: a port of pmModel
 * in server/push_property_test.go. On failure it shrinks the sequence to a
 * short one and prints it.
 *
 * CLIENT_MUTATORS_CASES=N runs N cases (default 300; pass bun test --timeout
 * for large N), and
 * CLIENT_MUTATORS_KNOWN_BUGS=1 also runs the variant that reaches known bugs.
 */
import { expect, test } from 'bun:test';
import * as hegel from '@hegeldev/hegel';
import * as gs from '@hegeldev/hegel/generators';

import { type FrontendDay, mutators } from './replicache';
import { fakeWriteTransaction } from './testing/fakeWriteTransaction';
import type { IsoDate } from './time';

const DATES = ['2024-09-05', '2024-09-06', '2024-11-03'];
// Zones without DST, with the offset the client writes; DST is tested elsewhere.
const ZONES: ReadonlyArray<readonly [zone: string, offset: string]> = [
  ['Asia/Taipei', '+08:00'],
  ['UTC', 'Z'],
  ['Asia/Kolkata', '+05:30'],
];

type DinnerSize = 'regular' | 'big';

/** One mutation, as its mutator's name and arguments. */
type Op =
  | {
      name: 'addPoop';
      args: { id: string; date: IsoDate; poopId: string; time: string };
    }
  | {
      name: 'setPoop';
      args: {
        id: string;
        date: IsoDate;
        poopId: string;
        time: string;
        onRun: boolean;
      };
    }
  | { name: 'removePoop'; args: { id: string; poopId: string } }
  | {
      name: 'setDayV2';
      args: {
        id: string;
        date: string;
        wakeUp: { time: string } | null;
        dinner: { size: DinnerSize | null } | null;
      };
    }
  | {
      name: 'setComment';
      args: { id: string; date: string; comment: string | null };
    };

const runMutator = (store: Map<string, unknown>, op: Op): Promise<void> => {
  const tx = fakeWriteTransaction(store);
  switch (op.name) {
    case 'addPoop':
      return mutators.addPoop(tx, op.args);
    case 'setPoop':
      return mutators.setPoop(tx, op.args);
    case 'removePoop':
      return mutators.removePoop(tx, op.args);
    case 'setDayV2':
      return mutators.setDayV2(tx, op.args);
    case 'setComment':
      return mutators.setComment(tx, op.args);
  }
};

// ---------------------------------------------------------------------------
// The model: what the server stores (pmModel in push_property_test.go).

interface ModelDay {
  id: string;
  date: string;
  wakeUp: string | null;
  dinner: DinnerSize | null;
  comment: string | null;
  poops: Map<string, { time: string; onRun: boolean }>;
}

/** Date -> day. The server keeps one day per date, under the first ID it saw. */
type Model = Map<string, ModelDay>;

const cloneModel = (m: Model): Model =>
  new Map([...m].map(([date, d]) => [date, { ...d, poops: new Map(d.poops) }]));

const getOrCreate = (m: Model, id: string, date: string): ModelDay => {
  let d = m.get(date);
  if (d == null) {
    d = {
      id,
      date,
      wakeUp: null,
      dinner: null,
      comment: null,
      poops: new Map(),
    };
    m.set(date, d);
  }
  return d;
};

const applyToModel = (m: Model, op: Op) => {
  switch (op.name) {
    case 'addPoop': {
      const { id, date, poopId, time } = op.args;
      getOrCreate(m, id, date).poops.set(poopId, { time, onRun: false });
      return;
    }
    case 'setPoop': {
      // The day is found by date, and must hold the poop.
      const { id, date, poopId, time, onRun } = op.args;
      const d = getOrCreate(m, id, date);
      if (d.poops.has(poopId)) d.poops.set(poopId, { time, onRun });
      return;
    }
    case 'removePoop':
      // Found by the poop's own ID, whatever day ID the client sent.
      for (const d of m.values()) d.poops.delete(op.args.poopId);
      return;
    case 'setDayV2': {
      const { id, date, wakeUp, dinner } = op.args;
      const d = getOrCreate(m, id, date);
      d.wakeUp = wakeUp?.time ?? null;
      d.dinner = dinner?.size ?? null;
      return;
    }
    case 'setComment': {
      const { id, date, comment } = op.args;
      getOrCreate(m, id, date).comment = comment;
      return;
    }
  }
};

/** The client store as a pull from this server state leaves it. */
const pulledStore = (m: Model): Map<string, unknown> =>
  new Map(
    [...m.values()].map((d) => [
      `day/${d.id}`,
      // The shape pull.go's dayResp sends, which Replicache stores as is.
      {
        id: d.id,
        date: d.date,
        coffeeTime: null,
        dinner: { size: d.dinner },
        wakeUp: d.wakeUp == null ? null : { time: d.wakeUp },
        poops: [...d.poops].map(([id, p]) => ({
          id,
          time: p.time,
          run: p.onRun ? { timeIntoRunMinutes: 0 } : null,
        })),
        comment: d.comment,
      },
    ]),
  );

// ---------------------------------------------------------------------------
// Comparing the client store with the model.

/** A time as its instant and zone, so equal times in other formats match. */
const normTime = (t: string): string => {
  const m = /^(.*)\[(.*)\]$/.exec(t);
  if (m == null) throw new Error(`bad time ${t}`);
  return `${new Date(m[1]).toISOString()}[${m[2]}]`;
};

interface NormDay {
  id: string;
  wakeUp: string | null;
  dinner: DinnerSize | null;
  comment: string | null;
  /** Sorted by ID: the server doesn't promise an order. */
  poops: Array<{ id: string; time: string; onRun: boolean }>;
}

const sortPoops = (poops: NormDay['poops']) =>
  poops.sort((a, b) => (a.id < b.id ? -1 : 1));

const normModel = (m: Model): Record<string, NormDay> =>
  Object.fromEntries(
    [...m.values()].map((d) => [
      d.date,
      {
        id: d.id,
        wakeUp: d.wakeUp == null ? null : normTime(d.wakeUp),
        dinner: d.dinner,
        comment: d.comment,
        poops: sortPoops(
          [...d.poops].map(([id, p]) => ({
            id,
            time: normTime(p.time),
            onRun: p.onRun,
          })),
        ),
      },
    ]),
  );

const storeDays = (store: Map<string, unknown>): FrontendDay[] =>
  [...store.values()] as FrontendDay[];

const normStore = (store: Map<string, unknown>): Record<string, NormDay> => {
  const out: Record<string, NormDay> = {};
  for (const [key, d] of store as Map<string, FrontendDay>) {
    expect(key).toBe(`day/${d.id}`);
    out[d.date] = {
      id: d.id,
      wakeUp: d.wakeUp == null ? null : normTime(d.wakeUp.time),
      // The server has no "no dinner": null and { size: null } are the same.
      dinner: d.dinner?.size ?? null,
      comment: d.comment ?? null,
      poops: sortPoops(
        d.poops.map((p) => ({
          id: p.id,
          time: normTime(p.time),
          onRun: p.run != null,
        })),
      ),
    };
  }
  return out;
};

// ---------------------------------------------------------------------------
// The state machine.

interface State {
  /** The server's state as of this device's last pull. */
  snapshot: Model;
  /** This device's mutations that the server hasn't acknowledged yet. */
  pending: Op[];
  /** This device's Replicache store: the snapshot plus its pending ops. */
  store: Map<string, unknown>;
  fresh: number;
  /** Whether to draw the inputs that reach known bugs. */
  knownBugs: boolean;
}

const freshId = (s: State, prefix: string) => `${prefix}-${++s.fresh}`;

/** What a device can see: one day per date and the poops in them. */
interface View {
  dayIds: Map<string, string>; // date -> day ID
  poops: Array<{ id: string; date: string; dayId: string }>;
}

const viewOf = (store: Map<string, unknown>): View => {
  const view: View = { dayIds: new Map(), poops: [] };
  for (const d of storeDays(store)) {
    view.dayIds.set(d.date, d.id);
    for (const p of d.poops) {
      view.poops.push({ id: p.id, date: d.date, dayId: d.id });
    }
  }
  view.poops.sort((a, b) => (a.id < b.id ? -1 : 1));
  return view;
};

/** A wall-clock time on date, as the client writes it (time.ts formatZoned). */
const drawTime = (tc: hegel.TestCase, date: string): string => {
  const [zone, offset] = tc.draw(gs.sampledFrom(ZONES), 'zone');
  const secs = tc.draw(gs.integers({ minValue: 0, maxValue: 86399 }), 'secs');
  const p2 = (n: number) => String(n).padStart(2, '0');
  const [h, m] = [Math.floor(secs / 3600), Math.floor(secs / 60) % 60];
  return `${date}T${p2(h)}:${p2(m)}:${p2(secs % 60)}${offset}[${zone}]`;
};

/**
 * Draws a mutation the way the UI makes one: on the day ID the device sees for
 * the date (or a new one if it sees none, or if `stale`, for a device that
 * hasn't pulled), on poops it sees (or now and then one it doesn't).
 */
const drawOp = (
  tc: hegel.TestCase,
  s: State,
  view: View,
  {
    stale,
    canSetPoop,
  }: { stale: boolean; canSetPoop: (dayId: string) => boolean },
): Op => {
  const dayIdFor = (date: string) =>
    (!stale && view.dayIds.get(date)) || freshId(s, 'day');
  const drawPoop = (filter: (dayId: string) => boolean) => {
    const seen = view.poops.filter((p) => filter(p.dayId));
    const unknown = tc.draw(gs.weightedBooleans(0.1), 'unknown poop');
    if (unknown || seen.length === 0) {
      const dates = [...view.dayIds].filter(([, id]) => filter(id));
      tc.assume(dates.length > 0);
      const [date, dayId] = tc.draw(gs.sampledFrom(dates), 'date');
      return { id: freshId(s, 'poop'), date, dayId };
    }
    return tc.draw(gs.sampledFrom(seen), 'poop');
  };

  const name = tc.draw(
    gs.sampledFrom([
      'addPoop',
      'setPoop',
      'removePoop',
      'setDayV2',
      'setComment',
    ] as const),
    'op',
  );
  switch (name) {
    case 'addPoop': {
      const date = tc.draw(gs.sampledFrom(DATES), 'date');
      return {
        name,
        args: {
          id: dayIdFor(date),
          date: date as IsoDate,
          poopId: freshId(s, 'poop'),
          time: drawTime(tc, date),
        },
      };
    }
    case 'setPoop': {
      const poop = drawPoop(canSetPoop);
      return {
        name,
        args: {
          id: stale ? freshId(s, 'day') : poop.dayId,
          date: poop.date as IsoDate,
          poopId: poop.id,
          time: drawTime(tc, poop.date),
          onRun: tc.draw(gs.booleans(), 'onRun'),
        },
      };
    }
    case 'removePoop': {
      const poop = drawPoop(() => true);
      return {
        name,
        args: { id: stale ? freshId(s, 'day') : poop.dayId, poopId: poop.id },
      };
    }
    case 'setDayV2': {
      const date = tc.draw(gs.sampledFrom(DATES), 'date');
      const hasWakeUp = tc.draw(gs.booleans(), 'has wake-up');
      const wakeUp = hasWakeUp ? { time: drawTime(tc, date) } : null;
      const hasDinner = tc.draw(gs.booleans(), 'has dinner');
      const dinner = hasDinner
        ? {
            size: tc.draw(
              gs.optional(gs.sampledFrom(['regular', 'big'] as const)),
              'dinner size',
            ),
          }
        : null;
      return { name, args: { id: dayIdFor(date), date, wakeUp, dinner } };
    }
    case 'setComment': {
      const date = tc.draw(gs.sampledFrom(DATES), 'date');
      const comment = tc.draw(gs.optional(gs.text({ maxSize: 12 })), 'comment');
      return { name, args: { id: dayIdFor(date), date, comment } };
    }
  }
};

const describeOp = (op: Op) => `${op.name} ${JSON.stringify(op.args)}`;

/** Replicache's rebase: the snapshot, with the pending ops replayed on top. */
const rebase = async (s: State) => {
  s.store = pulledStore(s.snapshot);
  for (const op of s.pending) await runMutator(s.store, op);
};

const machine: hegel.stateful.StateMachine<State> = {
  rules: {
    // This device runs a mutation now.
    localOp: {
      weight: 3,
      apply: async (tc: hegel.TestCase, s: State) => {
        // Known bug: setPoop misses when the day ID it was given is not the
        // one in the store, which happens when another device's day for the
        // date reaches the server first. See replicache.test.ts. So unless
        // knownBugs, setPoop only targets days the server has under that ID.
        const snapshotIds = new Set([...s.snapshot.values()].map((d) => d.id));
        const op = drawOp(tc, s, viewOf(s.store), {
          stale: false,
          canSetPoop: (dayId) => s.knownBugs || snapshotIds.has(dayId),
        });
        tc.note(`device runs ${describeOp(op)}`);
        s.pending.push(op);
        await runMutator(s.store, op);
      },
    },

    // Another device's mutation reaches the server, and this device pulls.
    // That device may not have pulled lately, so may use its own day IDs.
    serverOp: async (tc, s) => {
      const stale = tc.draw(gs.booleans(), 'other device is stale');
      const op = drawOp(tc, s, viewOf(pulledStore(s.snapshot)), {
        stale,
        canSetPoop: () => true,
      });
      tc.note(`another device's ${describeOp(op)} reaches the server`);
      applyToModel(s.snapshot, op);
      await rebase(s);
    },

    // The server applies this device's first n pending ops (a push), and
    // this device pulls: they're acknowledged, the rest are replayed.
    pull: async (tc, s) => {
      const n = tc.draw(
        gs.integers({ minValue: 0, maxValue: s.pending.length }),
        'acknowledged',
      );
      tc.note(`device pulls, with ${n} of ${s.pending.length} pending acked`);
      for (const op of s.pending.splice(0, n)) applyToModel(s.snapshot, op);
      await rebase(s);
    },
  },

  invariants: {
    // The device shows what the server will store once its pending ops land.
    storeMatchesServer: {
      alwaysCheck: true,
      check: (_tc, s) => {
        const expected = cloneModel(s.snapshot);
        for (const op of s.pending) applyToModel(expected, op);
        expect(normStore(s.store)).toEqual(normModel(expected));
      },
    },
    // Mutators find days by date, so the store never has two for one date.
    oneDayPerDate: {
      alwaysCheck: true,
      check: (_tc, s) => {
        const dates = storeDays(s.store).map((d) => d.date);
        expect(new Set(dates).size).toBe(dates.length);
      },
    },
  },
};

const run = (knownBugs: boolean) =>
  hegel.testAsync(
    async (tc) => {
      await hegel.stateful.runAsync(tc, machine, {
        snapshot: new Map(),
        pending: [],
        store: new Map(),
        fresh: 0,
        knownBugs,
      });
    },
    { testCases: Number(process.env.CLIENT_MUTATORS_CASES ?? 300) },
  );

test('client mutators agree with the server', () => run(false));

test.skipIf(process.env.CLIENT_MUTATORS_KNOWN_BUGS !== '1')(
  'client mutators agree with the server, including known bugs',
  () => run(true),
);
