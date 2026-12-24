// Two versions of a card: one on this phone, one in the account, both with
// the same link. Signing in leads here, and so does a row on the Account tab
// as long as a choice is open. Nothing is chosen in advance, and until the
// server has done what the user chose both versions stay on this phone: to
// leave this page changes nothing.

import { useCallback, useEffect, useState } from 'react';
import {
  ActivityIndicator, Alert, Image, Pressable, ScrollView, StyleSheet, Text, View,
} from 'react-native';
import { useRouter, Stack } from 'expo-router';
import { SafeAreaView } from 'react-native-safe-area-context';
import { Colors } from '@/constants/theme';
import { useColorScheme } from '@/hooks/use-color-scheme';
import type { ConflictResolution } from '@/lib/api';
import { findConflicts, resolveConflict, type MergeConflict } from '@/lib/auth';
import { TEMPLATES } from '@/lib/templates';
import type { Card } from '@/lib/types';

type Choice = ConflictResolution['winner'];

const TEXTS: [string, (c: Card) => string | undefined][] = [
  ['Label', c => c.label],
  ['Name', c => c.name],
  ['Title', c => c.title],
  ['Company', c => c.company],
  ['E-mail', c => c.emails?.join(', ')],
  ['Phone', c => c.phones?.join(', ')],
  ['Links', c => c.socials?.map(s => s.url).join(', ')],
  ['Template', c => [TEMPLATES.find(t => t.id === c.template)?.name, c.customColor].filter(Boolean).join(' ')],
];
const PICTURES = [['Photo', 'photoUrl'], ['Logo', 'brandLogoUrl']] as const;

export default function MergeScreen() {
  const router = useRouter();
  const color = { color: Colors[useColorScheme() === 'dark' ? 'dark' : 'light'].text };
  const [conflicts, setConflicts] = useState<MergeConflict[]>();
  const [failed, setFailed] = useState('');
  const [choices, setChoices] = useState<Record<string, Choice>>({});
  const [applying, setApplying] = useState(false);

  const load = useCallback(() => { findConflicts().then(setConflicts, e => setFailed(e.message)); }, []);
  useEffect(() => load(), [load]);

  const onSave = async (open: MergeConflict[]) => {
    if (applying) return;
    setApplying(true);
    const left = [...open];
    try {
      for (const c of open) {
        await resolveConflict(c, choices[c.local.id]);
        left.shift();
      }
      router.back();
    } catch (e) {
      setConflicts(left);
      Alert.alert('Not saved', `${(e as Error).message} Both versions are still on this phone.`);
    } finally {
      setApplying(false);
    }
  };

  const later = (
    <Pressable onPress={() => router.back()} disabled={applying} accessibilityRole="button" style={styles.later}>
      <Text style={styles.laterText}>Decide later</Text>
    </Pressable>
  );

  return (
    <>
      {/* No swipe away while the server is working: `back` would then leave another page. */}
      <Stack.Screen options={{ title: 'Sync your cards', gestureEnabled: !applying }} />
      <SafeAreaView style={styles.root} edges={['bottom']}>
        {failed ? (
          <View style={styles.center}>
            <Text style={[styles.message, color]}>{failed}</Text>
            <Pressable onPress={() => { setFailed(''); load(); }} accessibilityRole="button" style={styles.cta}>
              <Text style={styles.ctaText}>Try again</Text>
            </Pressable>
            {later}
          </View>
        ) : !conflicts ? (
          <View style={styles.center}>
            <ActivityIndicator />
          </View>
        ) : conflicts.length === 0 ? (
          <View style={styles.center}>
            <Text style={[styles.message, color]}>There is nothing to choose.</Text>
            <Pressable onPress={() => router.back()} accessibilityRole="button" style={styles.cta}>
              <Text style={styles.ctaText}>Done</Text>
            </Pressable>
          </View>
        ) : (
          <ScrollView contentContainerStyle={styles.scroll}>
            <Text style={[styles.intro, color]}>
              {conflicts.length === 1 ? 'This card is' : 'These cards are'} different on this phone and in your
              account. Choose what to keep. Until you save, nothing changes.
            </Text>
            {conflicts.map(c => (
              <ConflictRow
                key={c.local.id}
                conflict={c}
                choice={choices[c.local.id]}
                onChoose={ch => setChoices(prev => ({ ...prev, [c.local.id]: ch }))}
                color={color}
              />
            ))}
            <Pressable
              onPress={() => onSave(conflicts)}
              disabled={applying || conflicts.some(c => !choices[c.local.id])}
              accessibilityRole="button"
              style={[styles.saveBtn, (applying || conflicts.some(c => !choices[c.local.id])) && { opacity: 0.5 }]}
            >
              <Text style={styles.saveText}>{applying ? 'Saving…' : 'Save'}</Text>
            </Pressable>
            {later}
          </ScrollView>
        )}
      </SafeAreaView>
    </>
  );
}

function ConflictRow({ conflict: { local, remote }, choice, onChoose, color }: {
  conflict: MergeConflict;
  choice?: Choice;
  onChoose: (c: Choice) => void;
  color: { color: string };
}) {
  /** What one version has where the other is different. */
  const version = (card: Card, other: Card) => (
    <>
      {TEXTS.filter(([, of]) => (of(card) || '') !== (of(other) || '')).map(([name, of]) => (
        <Text key={name} style={[styles.choiceSub, color]}>{name}: {of(card) || 'none'}</Text>
      ))}
      {PICTURES.filter(([, field]) => (card[field] || '') !== (other[field] || '')).map(([name, field]) => (
        <View key={name} style={styles.pictureRow}>
          <Text style={[styles.choiceSub, color]}>{name}: {card[field] ? '' : 'none'}</Text>
          {card[field] ? <Image source={{ uri: card[field] }} style={styles.picture} resizeMode="contain" /> : null}
        </View>
      ))}
    </>
  );
  const button = (value: Choice, title: string, what: React.ReactNode) => (
    <Pressable
      onPress={() => onChoose(value)}
      style={[styles.choice, choice === value && styles.choiceActive]}
      accessibilityRole="radio"
      accessibilityState={{ checked: choice === value }}
    >
      <View style={[styles.radio, choice === value && styles.radioActive]}>
        {choice === value && <View style={styles.radioDot} />}
      </View>
      <View style={{ flex: 1 }}>
        <Text style={[styles.choiceTitle, color]}>{title}</Text>
        {what}
      </View>
    </Pressable>
  );
  return (
    <View style={styles.conflict}>
      <Text style={[styles.conflictName, color]}>{remote.name}</Text>
      {button('local', "Keep this phone's version", version(local, remote))}
      {button('remote', "Keep the account's version", version(remote, local))}
      {button('both', 'Keep both as separate cards', (
        <Text style={[styles.choiceSub, color]}>
          This phone&apos;s version gets a new link. An uploaded photo or logo stays with the account&apos;s card.
        </Text>
      ))}
    </View>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  center: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: 16, padding: 20 },
  message: { fontSize: 16, opacity: 0.7, textAlign: 'center' },
  scroll: { padding: 20, gap: 16 },
  intro: { fontSize: 14, opacity: 0.7, lineHeight: 20 },

  conflict: { backgroundColor: 'rgba(127,127,127,0.06)', borderRadius: 16, padding: 16, gap: 8 },
  conflictName: { fontSize: 17, fontWeight: '700', marginBottom: 6 },

  choice: { flexDirection: 'row', alignItems: 'center', gap: 12, padding: 12, borderRadius: 12, borderWidth: 1, borderColor: 'transparent', backgroundColor: 'rgba(127,127,127,0.08)' },
  choiceActive: { borderColor: '#0A66C2' },
  choiceTitle: { fontSize: 14, fontWeight: '600' },
  choiceSub: { fontSize: 12, opacity: 0.7, marginTop: 2 },
  pictureRow: { flexDirection: 'row', alignItems: 'center', gap: 8, marginTop: 2 },
  picture: { width: 40, height: 40, borderRadius: 6 },

  radio: { width: 20, height: 20, borderRadius: 10, borderWidth: 2, borderColor: 'rgba(127,127,127,0.4)', alignItems: 'center', justifyContent: 'center' },
  radioActive: { borderColor: '#0A66C2' },
  radioDot: { width: 10, height: 10, borderRadius: 5, backgroundColor: '#0A66C2' },

  saveBtn: { padding: 16, borderRadius: 999, backgroundColor: '#0A66C2', alignItems: 'center', marginTop: 8 },
  saveText: { color: '#fff', fontSize: 16, fontWeight: '700' },

  later: { padding: 12, alignItems: 'center' },
  laterText: { color: '#0A66C2', fontSize: 14 },

  cta: { paddingHorizontal: 24, paddingVertical: 12, borderRadius: 999, backgroundColor: '#0A66C2' },
  ctaText: { color: '#fff', fontSize: 16, fontWeight: '600' },
});
