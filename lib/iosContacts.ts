// iOS Contacts sync — on-device only.
//
// We scan the user's local Contacts looking for entries whose URL
// field matches `dynolabs.io/c/<slug>`. Those are Dynolabs cards
// the user saved at some point (via iPhone Camera, our app, or
// vCard share). We then check the slug against our current server
// state — if any fields changed, prompt the user to sync.
//
// Privacy: NEVER send the user's contact list to our server. All
// matching + comparison happens locally on the device.

import * as Contacts from 'expo-contacts';
import { config } from './config';

const SLUG_RE = new RegExp(
  `^https?://${config.webBase.replace(/^https?:\/\//, '').replace(/\./g, '\\.')}/c/([a-z2-9-]+)$`,
);

/** What an iPhone contact has of the fields we compare with a card. */
type Details = { phones?: string[]; emails?: string[]; title?: string; company?: string };

export type MatchedContact = {
  contactId: string;
  name: string;
  slug: string;
} & Details;

type ContactFields = Pick<Contacts.Contact, 'phoneNumbers' | 'emails' | 'jobTitle' | 'company'>;
const details = (c: ContactFields): Details => ({
  phones: c.phoneNumbers?.map(p => p.number ?? ''),
  emails: c.emails?.map(e => e.email ?? ''),
  title: c.jobTitle,
  company: c.company,
});

// The same number may be written in several ways.
const samePhone = (n: string) => n.replace(/[^\d+]/g, '').replace(/^00/, '+');
const sameEmail = (e: string) => e.trim().toLowerCase();
const missing = (card: string[] = [], contact: string[] = [], same: (s: string) => string) => {
  const known = new Set(contact.map(same));
  return card.filter(s => same(s) && !known.has(same(s)) && known.add(same(s)));
};

/** What the card has and the contact has not. The contact may hold what the user
 *  wrote, so nothing in it is replaced: a title or company only fills a gap. */
function additions(contact: Details, card: Details) {
  return {
    phones: missing(card.phones, contact.phones, samePhone),
    emails: missing(card.emails, contact.emails, sameEmail),
    title: contact.title ? undefined : card.title,
    company: contact.company ? undefined : card.company,
  };
}

export function needsUpdate(contact: Details, card: Details): boolean {
  const add = additions(contact, card);
  return !!(add.phones.length || add.emails.length || add.title || add.company);
}

export async function requestContactsPermission(): Promise<boolean> {
  try {
    const { status } = await Contacts.requestPermissionsAsync();
    return status === 'granted';
  } catch {
    return false;
  }
}

export async function getContactsPermissionStatus(): Promise<'granted' | 'denied' | 'undetermined'> {
  try {
    const { status } = await Contacts.getPermissionsAsync();
    return status as 'granted' | 'denied' | 'undetermined';
  } catch {
    return 'undetermined';
  }
}

/** Scan iOS Contacts for Dynolabs cards (matched by URL field).
 *  Returns one match per (contactId × slug) pair so duplicates are
 *  visible to the user during sync review. */
export async function findDynolabsContacts(): Promise<MatchedContact[]> {
  const granted = await getContactsPermissionStatus();
  if (granted !== 'granted') return [];
  const { data } = await Contacts.getContactsAsync({
    fields: [
      Contacts.Fields.Name,
      Contacts.Fields.UrlAddresses,
      Contacts.Fields.PhoneNumbers,
      Contacts.Fields.Emails,
      Contacts.Fields.JobTitle,
      Contacts.Fields.Company,
    ],
    pageSize: 0, // all
  });
  const out: MatchedContact[] = [];
  for (const c of data) {
    if (!c.urlAddresses?.length) continue;
    for (const u of c.urlAddresses) {
      const m = (u.url || '').match(SLUG_RE);
      if (!m) continue;
      out.push({
        contactId: c.id || '',
        name: c.name || (c.firstName || '') + ' ' + (c.lastName || ''),
        slug: m[1],
        ...details(c),
      });
    }
  }
  return out;
}

/** Add to an iOS Contact what the card has and it has not. Returns true
 *  if a write actually occurred (caller can show a small confirmation). */
export async function updateContactFromCard(contactId: string, card: Details): Promise<boolean> {
  try {
    const existing = await Contacts.getContactByIdAsync(contactId, [
      Contacts.Fields.Name,
      Contacts.Fields.PhoneNumbers,
      Contacts.Fields.Emails,
      Contacts.Fields.JobTitle,
      Contacts.Fields.Company,
    ]);
    if (!existing || !needsUpdate(details(existing), card)) return false;
    const add = additions(details(existing), card);
    // iOS leaves alone what is not named here, except the kind of contact.
    await Contacts.updateContactAsync({
      id: contactId,
      contactType: existing.contactType,
      ...(add.phones.length && {
        phoneNumbers: [...(existing.phoneNumbers ?? []), ...add.phones.map(n => ({ number: n, label: 'mobile' }))],
      }),
      ...(add.emails.length && {
        emails: [...(existing.emails ?? []), ...add.emails.map(e => ({ email: e, label: 'work' }))],
      }),
      ...(add.title && { jobTitle: add.title }),
      ...(add.company && { company: add.company }),
    });
    return true;
  } catch {
    return false;
  }
}

/** Create a NEW iOS Contact from a card. Returns the new contact id
 *  if successful, null otherwise. Caller decides whether to do this
 *  (e.g. after scanning a new card with "Save to iPhone Contacts" on). */
export async function createContactFromCard(card: {
  name: string;
  title?: string;
  company?: string;
  phones?: string[];
  emails?: string[];
  slug?: string;
  photoUrl?: string;
}): Promise<string | null> {
  try {
    const first = card.name.split(' ').slice(0, -1).join(' ') || card.name;
    const last = card.name.split(' ').slice(-1).join(' ');
    const contact: Contacts.Contact = {
      name: card.name,
      firstName: first,
      lastName: last,
      contactType: Contacts.ContactTypes.Person,
      jobTitle: card.title,
      company: card.company,
      phoneNumbers: (card.phones || []).map(n => ({ number: n, label: 'mobile' })),
      emails: (card.emails || []).map(e => ({ email: e, label: 'work' })),
      urlAddresses: card.slug
        ? [{ url: `${config.webBase}/c/${card.slug}`, label: 'profile' }]
        : [],
    };
    const id = await Contacts.addContactAsync(contact);
    return id;
  } catch {
    return null;
  }
}
