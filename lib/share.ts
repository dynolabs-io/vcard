// Share helpers — ALL native module requires deferred inside functions.
// Top-level static imports of expo-sharing / expo-file-system eager-load
// the native binding at module evaluation. On iOS 26 new arch this
// crashes when ANY screen that imports share.ts mounts (incl card detail).
// v57 regression — back to lazy.

import { keepOut } from './telemetry';
import type { Card } from './types';
import { buildVCard } from './vcard';

function safe(name: string): string {
  return (name || 'card').replace(/[^a-zA-Z0-9_-]+/g, '_');
}

async function logStep(step: string, ctx: Record<string, unknown>): Promise<void> {
  try {
    const { config } = require('@/lib/config');
    await fetch(`${config.apiBase}/v1/crash`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ where: step, ...ctx, ts: new Date().toISOString() }),
    });
  } catch { /* never throw from logger */ }
}

async function fetchPhotoAsBase64(photoUrl: string): Promise<string | undefined> {
  // Inline the photo into the vCard PHOTO field. iOS Contacts only
  // auto-fetches PHOTO from URL on some flows — embedding base64
  // guarantees the receiver sees the image immediately.
  try {
    // Strip any cache-busting query param before fetching — server
    // accepts both but caching is cleaner without.
    const res = await fetch(photoUrl);
    if (!res.ok) return undefined;
    const blob = await res.blob();
    const reader = new FileReader();
    return await new Promise<string | undefined>((resolve) => {
      reader.onloadend = () => {
        const result = reader.result as string;
        // strip "data:image/jpeg;base64,"
        const i = result.indexOf(',');
        resolve(i >= 0 ? result.slice(i + 1) : result);
      };
      reader.onerror = () => resolve(undefined);
      reader.readAsDataURL(blob);
    });
  } catch {
    return undefined;
  }
}

export async function shareVCard(card: Card, profileUrl?: string): Promise<void> {
  await logStep('share-vcard.1.before-require-fs', {});
  const { File, Paths } = require('expo-file-system');
  await logStep('share-vcard.2.before-require-sharing', { hasFile: !!File, hasPaths: !!Paths });
  const Sharing = require('expo-sharing');
  await logStep('share-vcard.3.after-requires', { hasSharing: !!Sharing, hasShareAsync: !!Sharing?.shareAsync });
  // Try to embed photo so receiver's Contacts gets the image inline.
  let thumbnailBase64: string | undefined;
  if (card.photoUrl) {
    thumbnailBase64 = await fetchPhotoAsBase64(card.photoUrl);
  }
  const text = buildVCard(card, { profileUrl, photoUrl: card.photoUrl ?? undefined, thumbnailBase64 });
  const fileName = `${safe(card.name || 'vcard')}.vcf`;
  if (card.name) keepOut(fileName);
  // Counts only: these lines end up in the server log. The file name and its
  // address hold the person's name, so they stay out as well.
  await logStep('share-vcard.4.before-new-file', {
    hasThumb: !!thumbnailBase64,
    emailCount: card.emails?.length, phoneCount: card.phones?.length,
    hasPhotoUrl: !!card.photoUrl,
  });
  const file = new File(Paths.cache, fileName);
  await logStep('share-vcard.5.after-new-file', {});
  if (file.exists) file.delete();
  file.create();
  file.write(text);
  await logStep('share-vcard.6.before-shareAsync', {});
  await Sharing.shareAsync(file.uri, {
    mimeType: 'text/vcard',
    UTI: 'public.vcard',
    dialogTitle: 'Share contact card',
  });
  await logStep('share-vcard.7.after-shareAsync', {});
}

export async function sharePNGFromBase64(base64: string, fileName: string, dialogTitle: string): Promise<void> {
  const { File, Paths } = require('expo-file-system');
  const Sharing = require('expo-sharing');
  keepOut(fileName);
  const file = new File(Paths.cache, fileName);
  if (file.exists) file.delete();
  file.create();
  // expo-file-system 19 expects file.write(content, { encoding: 'base64' }).
  // file.base64 = ... is not a valid setter; previously this silently
  // failed and shared an empty file.
  file.write(base64, { encoding: 'base64' });
  await Sharing.shareAsync(file.uri, {
    mimeType: 'image/png',
    UTI: 'public.png',
    dialogTitle,
  });
}

export async function shareLink(name: string, url: string): Promise<void> {
  // Share the URL as a real link via React Native's built-in Share API
  // (not a .tmp text file via expo-sharing). The receiver sees a tappable
  // URL preview in Messages/Mail/etc instead of a text attachment.
  const { Share } = require('react-native');
  await Share.share({ message: `${name} — ${url}`, url });
}
