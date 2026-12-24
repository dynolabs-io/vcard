// The storage of the phone, for everything the app keeps in AsyncStorage.
//
// If iOS cannot read what is stored under a key, the library says so once and then forgets the
// key: the next read finds nothing, and the next write of any key makes that last (2.2.0,
// RNCAsyncStorage.mm, _getValueForKey). The cards would be gone, though they are still on the
// disk. So after a failed read nothing is read or written any more until the app is started
// again. One step waits for the other: a write that is asked for meanwhile must not get ahead.

import AsyncStorage from '@react-native-async-storage/async-storage';
import { Alert } from 'react-native';
import { postCrash } from './telemetry';

const UNREADABLE = 'The iPhone could not read what this app has stored. Close the app and open it again.';

export class UnreadableError extends Error {}

let failed = false;
let last: Promise<unknown> = Promise.resolve();

/** Throws if something could not be read: then an empty list does not mean that there is nothing. */
export function mustBeReadable(): void {
  if (failed) throw new UnreadableError(UNREADABLE);
}

function step<T>(run: () => Promise<T>): Promise<T> {
  const done = last.then(() => {
    mustBeReadable();
    return run();
  });
  last = done.catch(() => {});
  return done;
}

export const disk = {
  getItem: (key: string) => step(async () => {
    try {
      return await AsyncStorage.getItem(key);
    } catch (e) {
      failed = true;
      Alert.alert('Please restart the app', `${UNREADABLE} What is stored stays as it is. If this message comes again, write to us.`);
      void postCrash({ where: 'storage-read', error: String(e) }); // has this ever happened on a real phone?
      throw new UnreadableError(UNREADABLE);
    }
  }),
  setItem: (key: string, value: string) => step(() => AsyncStorage.setItem(key, value)),
  removeItem: (key: string) => step(() => AsyncStorage.removeItem(key)),
};
