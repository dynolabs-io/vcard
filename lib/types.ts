// Domain types for the vCard app. The shape mirrors the backend's
// `vcard-api` Card resource so we can ship the same JSON over the wire
// once Phase 6 lands DB-backed CRUD.

export type CardTemplate = 'mono' | 'gradient' | 'glass' | 'custom';

export type Social = {
  kind: 'linkedin' | 'x' | 'instagram' | 'github' | 'website';
  url: string;
};

// Card shape mirrors the server (see services/vcard-api/cards/types.go).
// Fields use server-side names so we can JSON.stringify directly to the
// wire and JSON.parse responses straight back without a mapper.
export type Card = {
  id: string;            // server UUID once persisted; local UUID before first sync
  slug?: string;         // server-issued public slug for dynolabs.io/c/<slug>
  label: string;         // e.g. "Work", "Personal"
  name: string;
  title?: string;
  company?: string;
  emails: string[];
  phones: string[];
  socials: Social[];
  // Pictures: an https address after the upload, a file: address before it.
  // null = the user removed it; the server must hear that, undefined it does not.
  photoUrl?: string | null;     // face photo, on cdn.dynolabs.io
  brandLogoUrl?: string | null; // company/brand logo, separate from face photo
  template: CardTemplate;
  customColor?: string;  // hex, only when template === 'custom'
  deviceId?: string;     // bound at create time
  userId?: string;       // set when card is synced to a signed-in user
  /** Only on a card with an edit the server did not answer: the pictures changed in it,
   *  or none. It all goes with the next edit. */
  unsent?: ('photoUrl' | 'brandLogoUrl')[];
  /** Only from `publicCard`: its texts may be offensive. */
  offensive?: boolean;
  refused?: string;      // why the server did not take this new card; it is sent again after an edit
  createdAt: string | number;  // server returns ISO string; local stores epoch ms
  updatedAt: string | number;
};

export const emptyCard = (): Card => ({
  id: cryptoRandomId(),
  label: 'Work',
  name: '',
  emails: [],
  phones: [],
  socials: [],
  template: 'mono',
  createdAt: Date.now(),
  updatedAt: Date.now(),
});

function cryptoRandomId(): string {
  // RN runtime exposes crypto.getRandomValues. Fall back to Math.random
  // ONLY in unit-test contexts that lack a crypto polyfill.
  const a = new Uint8Array(16);
  if (typeof globalThis.crypto?.getRandomValues === 'function') {
    globalThis.crypto.getRandomValues(a);
  } else {
    for (let i = 0; i < a.length; i++) a[i] = Math.floor(Math.random() * 256);
  }
  return Array.from(a, b => b.toString(16).padStart(2, '0')).join('');
}
