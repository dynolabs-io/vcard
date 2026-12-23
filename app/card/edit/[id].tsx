// Edit existing card. Loads from local storage, presents the same form,
// PATCHes server + saves local on submit.

import { useLocalSearchParams, useRouter } from 'expo-router';
import { useEffect, useState } from 'react';
import { ActivityIndicator, Alert, View } from 'react-native';
import { CardForm } from '@/components/CardForm';
import { getCard } from '@/lib/storage';
import { deleteCardSynced, updateCardSynced } from '@/lib/sync';
import type { Card } from '@/lib/types';

export default function EditCard() {
  const { id } = useLocalSearchParams<{ id: string }>();
  const router = useRouter();
  const [initial, setInitial] = useState<Card | null>(null);
  const [deleting, setDeleting] = useState(false);

  useEffect(() => {
    if (!id) return;
    let cancelled = false;
    getCard(id).then(c => { if (!cancelled) setInitial(c ?? null); });
    return () => { cancelled = true; };
  }, [id]);

  if (!initial) {
    return (
      <View style={{ flex: 1, alignItems: 'center', justifyContent: 'center' }}>
        <ActivityIndicator />
      </View>
    );
  }

  const onSubmit = async (next: Card) => {
    const notice = await updateCardSynced(next); // a refusal is shown by the form
    if (notice) Alert.alert('Card saved', notice, [{ text: 'OK', onPress: () => router.back() }]);
    else router.back();
  };

  const onDelete = () =>
    Alert.alert(
      'Delete card',
      `Remove "${initial.label}: ${initial.name || '(no name)'}"?`,
      [
        { text: 'Cancel', style: 'cancel' },
        {
          text: 'Delete',
          style: 'destructive',
          onPress: async () => {
            setDeleting(true);
            try {
              await deleteCardSynced(initial);
            } catch (e) {
              setDeleting(false);
              Alert.alert('Could not delete card', (e as Error).message);
              return;
            }
            // Pop the edit modal AND the detail screen so we land back
            // on /cards. dismissAll first (modal), then back from detail.
            router.dismissAll?.();
            router.back();
          },
        },
      ],
    );

  return <CardForm initial={initial} onSubmit={onSubmit} onDelete={onDelete} deleting={deleting} submitLabel="Save changes" />;
}
