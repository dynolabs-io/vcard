// Stands in the place of what somebody else wrote when the server says that it may be
// offensive (api/services/vcard-api/offensive), until the user wants to see it.

import { Pressable, StyleSheet, Text, View } from 'react-native';

export const hidden = (what: string) => `Hidden: this ${what} may be offensive.`;

/** Not inside of anything that can be tapped: VoiceOver would not find "Show" there.
 *  `at` is the time it came: one covered entry looks like the next. */
export function Covered({ what, at, onShow }: { what: string; at?: string; onShow: () => void }) {
  return (
    <View style={styles.row}>
      <Text style={styles.text}>{hidden(what)}{at ? `\n${new Date(at).toLocaleString()}` : ''}</Text>
      <Pressable onPress={onShow} style={styles.button} accessibilityLabel={`Show this ${what}`} accessibilityRole="button">
        <Text style={styles.buttonText}>Show</Text>
      </Pressable>
    </View>
  );
}

const styles = StyleSheet.create({
  row: { flexGrow: 1, flexShrink: 1, flexDirection: 'row', alignItems: 'center', gap: 8 },
  text: { flex: 1, fontSize: 13, opacity: 0.6, lineHeight: 18 },
  button: { minHeight: 44, justifyContent: 'center', paddingHorizontal: 8 },
  buttonText: { fontSize: 15, color: '#0A66C2' },
});
