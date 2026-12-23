// Create-card route. Renders the shared CardForm with an empty card.
// After save we navigate to the new card's detail page so the Add to
// Apple Wallet button is one tap away.

import { useRouter } from 'expo-router';
import { Alert } from 'react-native';
import { CardForm } from '@/components/CardForm';
import { createCardSynced, sendPictures } from '@/lib/sync';
import { emptyCard, type Card } from '@/lib/types';

export default function NewCard() {
  const router = useRouter();

  const onSubmit = async (next: Card) => {
    const saved = await createCardSynced(next);
    if (!saved?.id) throw new Error('save returned empty');

    const notice = saved.slug ? await sendPictures(saved, next) : undefined;
    if (notice) {
      Alert.alert('Card saved', notice, [{ text: 'OK', onPress: () => router.back() }]);
      return;
    }
    // After save, return to the Cards carousel — the new card is now in
    // the list. The carousel doesn't auto-scroll to the newest card today
    // (Build 127 follow-up: auto-scroll to it).
    router.back();
  };

  return <CardForm initial={emptyCard()} onSubmit={onSubmit} submitLabel="Save card" />;
}
