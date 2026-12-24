// Scan a QR code — camera viewport that recognises any vCard or
// Dynolabs URL QR. On scan: parse the payload, fetch the card from
// the server (online mode) or use the embedded vCard text (offline
// mode), open the save sheet at /scan/save with the parsed card +
// auto-captured context (GPS, calendar event).
//
// Anonymous users: scan and save locally. Signed-in: also syncs to
// the user's server-side rolodex.

import { Stack, useRouter } from 'expo-router';
import { useEffect, useRef, useState } from 'react';
import { Alert, AppState, Pressable, StyleSheet, Text, View } from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import { CameraView, useCameraPermissions, type BarcodeScanningResult } from 'expo-camera';
import * as Linking from 'expo-linking';
import { SymbolView } from 'expo-symbols';
import { api, slugIn } from '@/lib/api';
import { OFFLINE_NAME } from '@/lib/scans';
import type { Card } from '@/lib/types';

// vCard or URL — detect which.
function parseScanned(data: string): { kind: 'url'; slug: string } | { kind: 'vcard'; text: string } | null {
  const trimmed = data.trim();
  if (trimmed.startsWith('BEGIN:VCARD')) return { kind: 'vcard', text: trimmed };
  const slug = /^https?:/i.test(trimmed) && slugIn(trimmed);
  return slug ? { kind: 'url', slug } : null;
}

// Parse a vCard 3.0 text into a minimal Card-like shape.
function parseVCard(text: string): Partial<Card> {
  const lines = text.split(/\r?\n/);
  const phones: string[] = [];
  const emails: string[] = [];
  let name = '', title = '', company = '', photoUrl = '';
  for (const raw of lines) {
    const line = raw.trim();
    if (line.startsWith('FN:')) name = line.slice(3);
    else if (line.startsWith('TITLE:')) title = line.slice(6);
    else if (line.startsWith('ORG:')) company = line.slice(4);
    else if (line.startsWith('TEL') && line.includes(':')) phones.push(line.split(':').slice(1).join(':'));
    else if (line.startsWith('EMAIL') && line.includes(':')) emails.push(line.split(':').slice(1).join(':'));
    else if (line.startsWith('PHOTO;VALUE=URI:')) photoUrl = line.slice('PHOTO;VALUE=URI:'.length);
  }
  return { name, title, company, phones, emails, photoUrl };
}

export default function ScanScreen() {
  const router = useRouter();
  const [permission, requestPermission, getPermission] = useCameraPermissions();
  const [scanned, setScanned] = useState(false);
  const lastData = useRef<string>('');

  useEffect(() => {
    if (permission && !permission.granted && permission.canAskAgain) {
      requestPermission();
    }
  }, [permission, requestPermission]);

  // Back from the Settings, where the camera may have been switched on.
  useEffect(() => {
    const app = AppState.addEventListener('change', state => { if (state === 'active') getPermission().catch(() => {}); });
    return () => app.remove();
  }, [getPermission]);

  const onBarcode = async (r: BarcodeScanningResult) => {
    if (scanned) return;
    if (r.data === lastData.current) return;
    lastData.current = r.data;
    const parsed = parseScanned(r.data);
    if (!parsed) {
      // Ignore non-vCard / non-Dynolabs QRs silently — keep scanning.
      return;
    }
    setScanned(true);
    try {
      let slug = '';
      let card: Partial<Card> = {};
      if (parsed.kind === 'url') {
        slug = parsed.slug;
        try {
          const full = await api.publicCard(slug);
          card = full;
        } catch {
          // Offline — server unreachable. Show a minimal record.
          card = { name: OFFLINE_NAME };
        }
      } else {
        card = parseVCard(parsed.text);
        // If the vCard had our profile URL, extract slug.
        slug = slugIn(parsed.text);
      }
      router.replace({
        pathname: '/scan/save',
        params: {
          slug,
          name: card.name || '',
          title: card.title || '',
          company: card.company || '',
          phone: card.phones?.[0] || '',
          email: card.emails?.[0] || '',
          photoUrl: card.photoUrl || '',
          offensive: card.offensive ? 'yes' : '',
        },
      });
    } catch (e) {
      Alert.alert('Scan failed', String(e));
      setScanned(false);
    }
  };

  if (!permission) {
    return <SafeAreaView style={styles.root} />;
  }
  if (!permission.granted) {
    // iOS asks once. After a "no" only the Settings can change it.
    const refused = !permission.canAskAgain;
    const openSettings = () => Linking.openSettings()
      .catch(() => Alert.alert('Could not open Settings', 'Open the Settings app, find Dynolabs vCard there and turn on Camera.'));
    return (
      <SafeAreaView style={styles.root}>
        <Stack.Screen options={{ title: 'Scan card' }} />
        <View style={styles.permPrompt}>
          <SymbolView name="qrcode.viewfinder" tintColor="#0A66C2"
            resizeMode="scaleAspectFit" style={{ width: 64, height: 64 }} />
          <Text style={styles.permTitle}>{refused ? 'The camera is off' : 'Scan a card'}</Text>
          <Text style={styles.permBody}>
            {refused
              ? 'To scan the QR code of a card, turn on Camera for this app in Settings.'
              : 'The app reads the QR code of a Dynolabs card with the camera.'}
          </Text>
          <Pressable onPress={refused ? openSettings : requestPermission} accessibilityRole="button" style={styles.cta}>
            <Text style={styles.ctaText}>{refused ? 'Open Settings' : 'Continue'}</Text>
          </Pressable>
        </View>
      </SafeAreaView>
    );
  }

  return (
    <SafeAreaView style={styles.root}>
      <Stack.Screen options={{ title: 'Scan card' }} />
      <CameraView
        style={StyleSheet.absoluteFillObject}
        facing="back"
        barcodeScannerSettings={{ barcodeTypes: ['qr'] }}
        onBarcodeScanned={onBarcode}
      />
      <View pointerEvents="none" style={styles.frame}>
        <View style={styles.viewfinder} />
        <Text style={styles.hint}>Aim at a Dynolabs QR</Text>
      </View>
    </SafeAreaView>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1, backgroundColor: '#000' },
  permPrompt: { flex: 1, alignItems: 'center', justifyContent: 'center', padding: 40, gap: 14 },
  permTitle: { fontSize: 22, fontWeight: '600', color: '#fff' },
  permBody: { fontSize: 15, color: 'rgba(255,255,255,0.7)', textAlign: 'center', lineHeight: 22 },
  cta: { marginTop: 16, paddingHorizontal: 24, paddingVertical: 12, borderRadius: 999, backgroundColor: '#0A66C2' },
  ctaText: { color: '#fff', fontSize: 16, fontWeight: '600' },
  frame: { flex: 1, alignItems: 'center', justifyContent: 'center' },
  viewfinder: { width: 260, height: 260, borderWidth: 2, borderColor: 'rgba(255,255,255,0.85)', borderRadius: 24 },
  hint: { color: 'rgba(255,255,255,0.85)', fontSize: 14, marginTop: 18 },
});
