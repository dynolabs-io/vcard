// Inbox tab — who has interacted with YOUR cards.
//
// Four sections:
//   • Scans               — totalScans, last7Days, last30Days, uniqueUsers
//   • Views and downloads — how often the page, the contact file and the pass were asked for
//   • Connections         — people who scanned a card and chose "Reveal me"
//   • Callback requests   — the leads: people who used the form "Want them to call
//                           you back?" on your public web profile dynolabs.io/c/<slug>
//
// Every connection and lead has a "..." button: block, delete, report. One that may
// be offensive is covered, with a "Show" button.
//
// All require sign-in (the server can only attribute reach/leads to
// a user via their card's user_id). Anonymous users see a sign-in CTA.

import * as Linking from 'expo-linking';
import { useFocusEffect, useRouter } from 'expo-router';
import { useCallback, useRef, useState } from 'react';
import {
  Alert, FlatList, Pressable, ScrollView, StyleSheet, Text, View,
} from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import { SymbolView } from 'expo-symbols';
import { Covered } from '@/components/Covered';
import { useTakeOut } from '@/hooks/use-take-out';
import { api, isGone, type InboxSummary, type Lead, type ReachStats, type RevealedScanner } from '@/lib/api';
import { getAuthSnapshot } from '@/lib/auth';
import { listCards } from '@/lib/storage';

const CANCEL = { text: 'Cancel', style: 'cancel' } as const;
/** Asks first, then does it. */
const ask = (title: string, text: string, button: string, onPress: () => void) =>
  Alert.alert(title, text, [CANCEL, { text: button, style: 'destructive', onPress }]);
const sayReported = () => Alert.alert('Reported', 'Thank you. We look into every report.');

export default function InboxScreen() {
  const router = useRouter();
  const [summary, setSummary] = useState<InboxSummary | null>(null);
  const [leads, setLeads] = useState<Lead[]>([]);
  const [connections, setConnections] = useState<RevealedScanner[]>([]);
  const [reach, setReach] = useState<ReachStats['totals'] | null>(null);
  const [signedIn, setSignedIn] = useState(getAuthSnapshot().signedIn);
  const { isIn, takeOut } = useTakeOut();
  const [shown, setShown] = useState<string[]>([]); // the ids, until the user leaves the Inbox

  const isCovered = (e: Lead | RevealedScanner) => !!e.offensive && !shown.includes(e.id ?? '');
  const show = (e: Lead | RevealedScanner) => setShown(ids => [...ids, e.id ?? '']);
  const nameOf = (c: RevealedScanner) => (isCovered(c) ? 'this person' : c.name || c.email || '(unknown)');
  const senderOf = (l: Lead) => (isCovered(l) ? 'this request' : l.fromName || l.fromEmail || l.fromPhone || '(anonymous)');

  const latest = useRef(0);
  const load = useCallback(async () => {
    const mine = ++latest.current;
    setSignedIn(getAuthSnapshot().signedIn);
    if (!getAuthSnapshot().signedIn) {
      setSummary(null);
      setLeads([]);
      setConnections([]);
      setReach(null);
      return;
    }
    try {
      const [s, l, c, r] = await Promise.all([
        api.scansInbox(),
        api.leadsList(),
        api.connectionsList(),
        reachOfAllCards(),
      ]);
      if (mine !== latest.current) return;
      setSummary(s);
      setLeads(l);
      setConnections(c);
      setReach(r);
    } catch { /* offline ok */ }
  }, []);

  useFocusEffect(useCallback(() => {
    load();
    return () => { latest.current++; setShown([]); };
  }, [load]));

  // After each of these the Inbox is loaded again: an answer that was on its way may
  // still have the row, and the session may be over.
  const block = (c: RevealedScanner) => takeOut(c.userId, () => api.blockUser(c.userId),
    () => setConnections(all => all.filter(x => x.userId !== c.userId)), 'Could not block').then(load);

  const dropLead = (l: Lead, how: () => Promise<unknown>, failed: string) => takeOut(l.id, how,
    () => setLeads(all => all.filter(x => x.id !== l.id)), failed).then(load);

  const reportConnection = (c: RevealedScanner) => api.report('connection', c.id).then(sayReported,
    e => Alert.alert('Could not report', isGone(e) ? 'This entry is not there any more.' : 'Please try again later.')).then(load);

  const connectionOptions = (c: RevealedScanner) => Alert.alert(isCovered(c) ? 'Hidden person' : nameOf(c), undefined, [
    { text: 'Block', style: 'destructive', onPress: () => ask(
      `Block ${nameOf(c)}?`,
      'You no longer see them under Connections, also if they scan a card of yours again. They are not told. You can unblock them at the top of the Inbox. The callback form on your public profile stays open to everybody.',
      'Block', () => block(c)) },
    { text: 'Report', style: 'destructive', onPress: () => ask(
      `Report ${nameOf(c)}?`,
      'We get a copy of their name and email, and of the place, event and time you see here. They are not told. To no longer see them, block them.',
      'Report', () => reportConnection(c)) },
    CANCEL,
  ]);

  const leadOptions = (l: Lead) => Alert.alert(isCovered(l) ? 'Hidden request' : senderOf(l), undefined, [
    { text: 'Delete', style: 'destructive', onPress: () => ask(
      'Delete this request?', 'This cannot be undone.',
      'Delete', () => dropLead(l, () => api.leadsDelete(l.id), 'Could not delete')) },
    { text: 'Report', style: 'destructive', onPress: () => ask(
      'Report this request?',
      'We get a copy of it: name, email, phone, message and time. The sender is not told. The request is deleted from your Inbox. This cannot be undone.',
      'Report', () => dropLead(l, () => api.report('lead', l.id).then(sayReported), 'Could not report')) },
    CANCEL,
  ]);

  if (!signedIn) {
    return (
      <SafeAreaView style={styles.root} edges={['top']}>
        <View style={styles.header}><Text style={styles.title} maxFontSizeMultiplier={1.4}>Inbox</Text></View>
        <ScrollView contentContainerStyle={styles.empty} alwaysBounceVertical={false}>
          <SymbolView name="tray.fill" tintColor="rgba(60,60,67,0.3)"
            resizeMode="scaleAspectFit" style={{ width: 64, height: 64 }} />
          <Text style={styles.emptyTitle} maxFontSizeMultiplier={2}>Sign in to see your inbox</Text>
          <Text style={styles.emptyBody}>
            Once signed in you can see how often your card was opened, who
            scanned it and shared their name with you, and any callback
            requests from your public profile.
          </Text>
          <Pressable
            onPress={() => router.push('/(tabs)/account')}
            style={styles.cta}
          >
            <Text style={styles.ctaText}>Sign in</Text>
          </Pressable>
        </ScrollView>
      </SafeAreaView>
    );
  }

  // Somebody who opens the card with the phone camera is in `reach` only.
  const opened = reach ? reach.profile + reach.vcf + reach.pkpass : 0;
  const shownLeads = leads.filter(l => isIn(l.id));
  const shownConnections = connections.filter(c => isIn(c.userId));
  const empty = !summary || (summary.totalScans === 0 && opened === 0 && shownLeads.length === 0 && shownConnections.length === 0);

  return (
    <SafeAreaView style={styles.root} edges={['top']}>
      <View style={styles.header}>
        <Text style={styles.title} maxFontSizeMultiplier={1.4}>Inbox</Text>
        <Pressable
          style={styles.blockedBtn}
          onPress={() => router.push('/blocked')}
          accessibilityLabel="Blocked people"
          accessibilityRole="button"
          testID="inbox-blocked"
        >
          <SymbolView name="person.crop.circle.badge.xmark" tintColor="#0A66C2"
            resizeMode="scaleAspectFit" style={{ width: 22, height: 22 }} weight="semibold" />
        </Pressable>
      </View>
      {empty ? (
        <ScrollView contentContainerStyle={styles.empty} alwaysBounceVertical={false}>
          <SymbolView name="tray.fill" tintColor="rgba(60,60,67,0.3)"
            resizeMode="scaleAspectFit" style={{ width: 64, height: 64 }} />
          <Text style={styles.emptyTitle} maxFontSizeMultiplier={2}>No activity yet</Text>
          <Text style={styles.emptyBody}>
            Share your card to see scan stats and callback requests here.
          </Text>
        </ScrollView>
      ) : (
        <FlatList
          data={shownLeads}
          keyExtractor={l => l.id}
          contentContainerStyle={{ paddingBottom: 24 }}
          ListHeaderComponent={
            summary ? (
              <View style={styles.reach}>
                <Text style={styles.sectionTitle}>SCANS WITH THIS APP</Text>
                <View style={styles.reachGrid}>
                  <Stat label="Total scans" value={summary.totalScans} />
                  <Stat label="Last 7 days" value={summary.last7Days} />
                  <Stat label="Last 30 days" value={summary.last30Days} />
                  <Stat label="Unique users" value={summary.uniqueUsers} />
                </View>
                {reach && (
                  <>
                    <Text style={[styles.sectionTitle, { marginTop: 16 }]}>VIEWS AND DOWNLOADS, LAST 30 DAYS</Text>
                    <View style={styles.reachGrid}>
                      <Stat label="Profile views" value={reach.profile} />
                      <Stat label="Contact downloads" value={reach.vcf} />
                      <Stat label="Wallet downloads" value={reach.pkpass} />
                    </View>
                  </>
                )}
                {shownConnections.length > 0 && (
                  <>
                    <Text style={[styles.sectionTitle, { marginTop: 16 }]}>CONNECTIONS</Text>
                    {shownConnections.map(c => (
                      <View key={c.userId + c.scannedAt} style={styles.connectionRow}>
                        {isCovered(c) ? <Covered what="entry" at={c.scannedAt} onShow={() => show(c)} /> : (
                          <View style={{ flex: 1 }}>
                            <Text style={styles.connName}>{nameOf(c)}</Text>
                            <Text style={styles.connMeta}>
                              {c.placeName ? `📍 ${c.placeName} · ` : ''}
                              {c.eventName ? `📅 ${c.eventName} · ` : ''}
                              {new Date(c.scannedAt).toLocaleString()}
                            </Text>
                          </View>
                        )}
                        <OptionsButton of={nameOf(c)} onPress={() => connectionOptions(c)} />
                      </View>
                    ))}
                  </>
                )}
                <Text style={[styles.sectionTitle, { marginTop: 16 }]}>CALLBACK REQUESTS</Text>
                {shownLeads.length === 0 && (
                  <Text style={styles.smallHint}>
                    No callback requests yet. Share the link of your card: whoever
                    opens it can ask you to call them back.
                  </Text>
                )}
              </View>
            ) : null
          }
          renderItem={({ item }) => (
            <View style={styles.leadRow}>
              {isCovered(item) ? <Covered what="message" at={item.createdAt} onShow={() => show(item)} /> : (
                <Pressable
                  style={{ flex: 1 }}
                  onPress={() => {
                    if (item.fromEmail) {
                      Linking.openURL(`mailto:${item.fromEmail}`).catch(() => {});
                    } else if (item.fromPhone) {
                      Linking.openURL(`tel:${item.fromPhone}`).catch(() => {});
                    }
                  }}
                >
                  <Text style={styles.leadName}>{senderOf(item)}</Text>
                  {item.message ? (
                    <Text style={styles.leadMessage} numberOfLines={3}>{item.message}</Text>
                  ) : null}
                  <View style={styles.leadMeta}>
                    {item.fromEmail ? <Text style={styles.leadMetaText}>✉️ {item.fromEmail}</Text> : null}
                    {item.fromPhone ? <Text style={styles.leadMetaText}>📞 {item.fromPhone}</Text> : null}
                    <Text style={styles.leadMetaText}>
                      {new Date(item.createdAt).toLocaleString()}
                    </Text>
                  </View>
                </Pressable>
              )}
              <OptionsButton of={senderOf(item)} onPress={() => leadOptions(item)} />
            </View>
          )}
        />
      )}
    </SafeAreaView>
  );
}

/** How often the page, the contact file and the Wallet pass of the cards on this phone
 *  were asked for. Nobody knows who kept them: "saved" or "added" would not be true. A
 *  card the server gives no numbers for (another owner, no connection) is left out. */
async function reachOfAllCards(): Promise<ReachStats['totals']> {
  const slugs = (await listCards()).flatMap(c => c.slug ?? []);
  const answers = await Promise.all(slugs.map(slug => api.inboxReach(slug).then(r => r.totals, () => null)));
  const sum = (kind: keyof ReachStats['totals']) => answers.reduce((n, t) => n + (t?.[kind] ?? 0), 0);
  return { profile: sum('profile'), vcf: sum('vcf'), pkpass: sum('pkpass') };
}

/** The "..." of a row. It stands beside what can be tapped and never inside: VoiceOver would not find it there. */
function OptionsButton({ of, onPress }: { of: string; onPress: () => void }) {
  return (
    <Pressable onPress={onPress} style={styles.options} accessibilityLabel={`Options for ${of}`} accessibilityRole="button">
      <SymbolView name="ellipsis" tintColor="rgba(60,60,67,0.6)"
        resizeMode="scaleAspectFit" style={{ width: 20, height: 20 }} />
    </Pressable>
  );
}

function Stat({ label, value }: { label: string; value: number }) {
  return (
    <View style={styles.stat}>
      <Text style={styles.statValue}>{value.toLocaleString()}</Text>
      <Text style={styles.statLabel}>{label}</Text>
    </View>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  header: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center', paddingHorizontal: 20, paddingTop: 16, paddingBottom: 8 },
  title: { fontSize: 34, fontWeight: '700', letterSpacing: -0.5 },
  blockedBtn: { width: 36, height: 36, borderRadius: 18, backgroundColor: 'rgba(127,127,127,0.12)', alignItems: 'center', justifyContent: 'center' },
  empty: { flexGrow: 1, alignItems: 'center', justifyContent: 'center', padding: 40, gap: 12 },
  emptyTitle: { fontSize: 22, fontWeight: '600', textAlign: 'center' },
  emptyBody: { fontSize: 15, textAlign: 'center', opacity: 0.7, lineHeight: 22 },
  cta: { marginTop: 16, paddingHorizontal: 24, paddingVertical: 12, borderRadius: 999, backgroundColor: '#0A66C2' },
  ctaText: { color: '#fff', fontSize: 16, fontWeight: '600' },
  reach: { paddingHorizontal: 20, paddingTop: 4 },
  sectionTitle: { fontSize: 12, fontWeight: '700', letterSpacing: 1.2, opacity: 0.55, marginBottom: 10 },
  reachGrid: { flexDirection: 'row', flexWrap: 'wrap', gap: 10 },
  stat: { flex: 1, minWidth: '47%', padding: 16, borderRadius: 14, backgroundColor: 'rgba(127,127,127,0.08)' },
  statValue: { fontSize: 28, fontWeight: '700', color: '#0A66C2' },
  statLabel: { fontSize: 12, opacity: 0.7, marginTop: 4 },
  smallHint: { fontSize: 13, opacity: 0.6, lineHeight: 19, marginBottom: 12 },
  options: { width: 44, height: 44, alignItems: 'center', justifyContent: 'center' },
  leadRow: { flexDirection: 'row', marginHorizontal: 20, marginBottom: 10, padding: 14, paddingRight: 4, borderRadius: 14, backgroundColor: 'rgba(127,127,127,0.08)' },
  leadName: { fontSize: 16, fontWeight: '600' },
  leadMessage: { fontSize: 13, opacity: 0.8, marginTop: 4, lineHeight: 18 },
  leadMeta: { flexDirection: 'row', flexWrap: 'wrap', gap: 8, marginTop: 8 },
  leadMetaText: { fontSize: 11, color: 'rgba(60,60,67,0.55)' },
  connectionRow: { flexDirection: 'row', alignItems: 'center', paddingVertical: 10, borderTopWidth: StyleSheet.hairlineWidth, borderColor: 'rgba(127,127,127,0.2)' },
  connName: { fontSize: 14, fontWeight: '500' },
  connMeta: { fontSize: 11, color: 'rgba(60,60,67,0.55)', marginTop: 2 },
});
