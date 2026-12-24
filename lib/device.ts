// Device identity. v1 has no accounts; cards are bound to a stable
// per-install UUID stored in AsyncStorage. Whoever knows the id of an
// unclaimed card's device can change that card, so a new id comes from the
// native random source (Expo's own uuid; Hermes has no `crypto`).

import { uuid } from 'expo-modules-core';
import { disk } from './disk';

const KEY = 'device.id';

let cachedId: string | null = null;

export async function getDeviceId(): Promise<string> {
  if (cachedId) return cachedId;
  const existing = await disk.getItem(KEY);
  if (existing) {
    cachedId = existing;
    return existing;
  }
  const fresh = uuid.v4();
  await disk.setItem(KEY, fresh);
  cachedId = fresh;
  return fresh;
}
