import type { WriteTransaction } from 'replicache';

/**
 * A fake Replicache transaction over a plain map, for running mutators in
 * tests: just get, set and scan by prefix. Like Replicache, scan returns
 * entries in key order.
 */
export const fakeWriteTransaction = (
  store: Map<string, unknown>,
): WriteTransaction =>
  ({
    get: async (key: string) => store.get(key),
    set: async (key: string, value: unknown) => {
      store.set(key, value);
    },
    scan: ({ prefix }: { prefix: string }) => ({
      entries: () => ({
        toArray: async () =>
          [...store.entries()]
            .filter(([key]) => key.startsWith(prefix))
            .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)),
      }),
    }),
  }) as unknown as WriteTransaction;
