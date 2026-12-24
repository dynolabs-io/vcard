// Blocked people — whom the user has blocked in the Inbox, with the way back.

import { useEffect, useState } from 'react';
import { ActivityIndicator, FlatList, Pressable, StyleSheet, Text, View } from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import { Covered } from '@/components/Covered';
import { useTakeOut } from '@/hooks/use-take-out';
import { api, type BlockedPerson } from '@/lib/api';

export default function BlockedScreen() {
  const [people, setPeople] = useState<BlockedPerson[] | null>(null);
  const [failed, setFailed] = useState(false);
  const { isIn, takeOut } = useTakeOut();
  const [shown, setShown] = useState<string[]>([]);
  const isCovered = (p: BlockedPerson) => !!p.offensive && !shown.includes(p.userId);

  useEffect(() => {
    api.blocksList()
      .then(r => setPeople(r.people ?? r.blocked.map(userId => ({ userId }))))
      .catch(() => setFailed(true));
  }, []);

  const unblock = ({ userId }: BlockedPerson) => takeOut(userId, () => api.unblockUser(userId),
    () => setPeople(all => all && all.filter(p => p.userId !== userId)), 'Could not unblock');

  if (!people) {
    return (
      <SafeAreaView style={[styles.root, styles.center]} edges={['bottom']}>
        {failed ? <Text style={styles.hint}>Could not load the list. Please try again later.</Text> : <ActivityIndicator />}
      </SafeAreaView>
    );
  }

  return (
    <SafeAreaView style={styles.root} edges={['bottom']}>
      <FlatList
        data={people.filter(p => isIn(p.userId))}
        keyExtractor={p => p.userId}
        contentContainerStyle={styles.list}
        ListHeaderComponent={
          <Text style={styles.hint}>
            People you block no longer appear under Connections in your Inbox.
          </Text>
        }
        ListEmptyComponent={<Text style={styles.name}>You have not blocked anybody.</Text>}
        renderItem={({ item }) => (
          <View style={styles.row}>
            <View style={{ flex: 1 }}>
              {isCovered(item) ? <Covered what="name" onShow={() => setShown(ids => [...ids, item.userId])} />
                : <Text style={styles.name}>{item.name || '(unknown)'}</Text>}
              {item.blockedAt ? (
                <Text style={styles.meta}>Blocked on {new Date(item.blockedAt).toLocaleDateString()}</Text>
              ) : null}
            </View>
            <Pressable
              onPress={() => unblock(item)}
              style={styles.button}
              accessibilityLabel={`Unblock ${isCovered(item) ? 'this person' : item.name || '(unknown)'}`}
              accessibilityRole="button"
            >
              <Text style={styles.buttonText}>Unblock</Text>
            </Pressable>
          </View>
        )}
      />
    </SafeAreaView>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  center: { alignItems: 'center', justifyContent: 'center', padding: 40 },
  list: { padding: 20 },
  hint: { fontSize: 13, opacity: 0.6, lineHeight: 19, marginBottom: 12 },
  row: { flexDirection: 'row', alignItems: 'center', gap: 12, paddingVertical: 6, borderTopWidth: StyleSheet.hairlineWidth, borderColor: 'rgba(127,127,127,0.2)' },
  name: { fontSize: 15, fontWeight: '500' },
  meta: { fontSize: 11, color: 'rgba(60,60,67,0.55)', marginTop: 2 },
  button: { minHeight: 44, justifyContent: 'center', paddingHorizontal: 8 },
  buttonText: { fontSize: 15, color: '#0A66C2' },
});
