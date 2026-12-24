import { useState } from 'react';
import { Alert } from 'react-native';

import { isGone } from '@/lib/api';

/** Takes a row out of a list at once, while the server is asked to do so. `done` drops it
 *  from the list. If the server does not do it, the row is back at its place and the user is told. */
export function useTakeOut() {
  const [out, setOut] = useState<string[]>([]);

  const takeOut = async (id: string, ask: () => Promise<unknown>, done: () => void, failed: string) => {
    setOut(ids => [...ids, id]);
    try {
      await ask().catch(e => { if (!isGone(e)) throw e; });
      done();
    } catch {
      Alert.alert(failed, 'Please try again later.');
    } finally {
      setOut(ids => ids.filter(x => x !== id));
    }
  };

  return { isIn: (id: string) => !out.includes(id), takeOut };
}
