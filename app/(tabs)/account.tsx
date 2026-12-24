// Account tab — sign in (optional), profile, settings.
//
// Anonymous use is fully supported — every other tab works without
// signing in. Sign-in unlocks: (a) cards sync across devices,
// (b) auto-fill from LinkedIn (Build 128), (c) Inbox attribution
// (Build 130).

import { useEffect, useState } from 'react';
import {
  Alert, Pressable, ScrollView, StyleSheet, Text, View,
} from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import Constants from 'expo-constants';
import * as Linking from 'expo-linking';
import { SymbolView } from 'expo-symbols';
import {
  accountDeleted, deleteAccount, getAuthSnapshot, isAppleSignInAvailable, signInWithApple, signInWithLinkedIn,
  signOut, subscribe, type AuthState,
} from '@/lib/auth';
import { ApiError } from '@/lib/api';
import { config } from '@/lib/config';
import { UnreadableError } from '@/lib/disk';

const openPage = (url: string) =>
  Linking.openURL(url).catch(() => Alert.alert('Could not open the page', url));

/** As in the App Store and TestFlight: version (build). */
const version = [Constants.expoConfig?.version, Constants.platform?.ios?.buildNumber && `(${Constants.platform.ios.buildNumber})`]
  .filter(Boolean).join(' ');

export default function AccountScreen() {
  const [state, setState] = useState<AuthState>(getAuthSnapshot());
  const [appleAvailable, setAppleAvailable] = useState(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    const unsub = subscribe(setState);
    isAppleSignInAvailable().then(setAppleAvailable).catch(() => setAppleAvailable(false));
    return unsub;
  }, []);

  const onSignInApple = async () => {
    if (busy) return;
    setBusy(true);
    try {
      const r = await signInWithApple();
      if (!r) return;
      // Silent on success — Account tab flips to SIGNED IN state.
      // Conflicts still need user intervention.
      if (r.conflicts.length > 0) {
        Alert.alert(
          'Resolve sync conflicts',
          `${r.conflicts.length} cards exist both on this device and your account. Pick which to keep.`,
          [{ text: 'OK' }],
        );
      }
    } catch (e) {
      Alert.alert('Sign in failed', String(e));
    } finally {
      setBusy(false);
    }
  };

  const onSignInLinkedIn = async () => {
    if (busy) return;
    setBusy(true);
    try {
      await signInWithLinkedIn();
      // Silent on success.
    } catch (e) {
      Alert.alert('LinkedIn sign in failed', String(e));
    } finally {
      setBusy(false);
    }
  };

  const runDelete = async () => {
    if (busy) return;
    setBusy(true);
    try {
      await deleteAccount();
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) {
        Alert.alert('You have been signed out', 'This session is no longer valid. If the account still exists, sign in again to delete it.');
      } else if (accountDeleted(getAuthSnapshot().token)) {
        Alert.alert('Account deleted', 'Your account is deleted. Its cards and the contacts you scanned could not all be removed from this phone. Close the app and open it again: it removes them then.');
      } else if (e instanceof UnreadableError) {
        Alert.alert('Account not deleted', `${e.message} Then try again.`);
      } else {
        // It may have worked: then the app hears so later, and says "Account deleted".
        Alert.alert('Deletion not confirmed', 'The server did not say whether your account is deleted. Check your connection and try again.');
      }
    } finally {
      setBusy(false);
    }
  };

  const onSignOut = () => signOut().catch(e => Alert.alert('Sign out failed', String(e)));

  const onDeleteAccount = () =>
    Alert.alert(
      'Delete account?',
      'This permanently deletes your account, your cards and their photos, the leads you received and the contacts you scanned, also on this phone. Contacts you saved to iPhone Contacts stay. Shared links stop working. A Wallet pass that somebody has already saved keeps the details on it. This cannot be undone.',
      [
        { text: 'Cancel', style: 'cancel' },
        { text: 'Delete account', style: 'destructive', onPress: runDelete },
      ],
    );

  return (
    <SafeAreaView style={styles.root}>
      <ScrollView contentContainerStyle={styles.scroll}>
        <Text style={styles.title}>Account</Text>

        {!state.signedIn ? (
          <View style={styles.section}>
            <Text style={styles.sectionTitle}>SIGN IN (OPTIONAL)</Text>
            <Text style={styles.help}>
              Use the app fully without signing in. Sign in to sync across
              devices and auto-fill from LinkedIn.
            </Text>
            <Pressable
              onPress={onSignInLinkedIn}
              style={[styles.btnPrimary, busy && styles.btnDisabled]}
              accessibilityLabel="Continue with LinkedIn"
              accessibilityRole="button"
              testID="signin-linkedin"
            >
              <SymbolView name="link" tintColor="#fff" resizeMode="scaleAspectFit"
                style={{ width: 18, height: 18, marginRight: 8 }} weight="semibold" />
              <Text style={styles.btnPrimaryText}>Continue with LinkedIn</Text>
            </Pressable>
            {appleAvailable && (
              <Pressable
                onPress={onSignInApple}
                style={[styles.btnSecondary, busy && styles.btnDisabled]}
                accessibilityLabel="Sign in with Apple"
                accessibilityRole="button"
                testID="signin-apple"
              >
                <SymbolView name="applelogo" tintColor="#000" resizeMode="scaleAspectFit"
                  style={{ width: 18, height: 18, marginRight: 8 }} weight="semibold" />
                <Text style={styles.btnSecondaryText}>Sign in with Apple</Text>
              </Pressable>
            )}
          </View>
        ) : (
          <View style={styles.section}>
            <Text style={styles.sectionTitle}>SIGNED IN</Text>
            <View style={styles.profile}>
              <View style={styles.profileAvatar}>
                <Text style={styles.profileInitials}>
                  {(state.user?.name || '?').split(/\s+/).map(w => w[0]).slice(0, 2).join('').toUpperCase() || '·'}
                </Text>
              </View>
              <View style={{ flex: 1 }}>
                <Text style={styles.profileName}>{state.user?.name || '(no name)'}</Text>
                {state.user?.email && <Text style={styles.profileEmail}>{state.user.email}</Text>}
                <Text style={styles.profileSync}>Synced</Text>
              </View>
            </View>
          </View>
        )}

        <View style={styles.section}>
          <Text style={styles.sectionTitle}>ABOUT</Text>
          <Pressable
            onPress={() => openPage(config.privacyUrl)}
            style={styles.linkRow}
            accessibilityLabel="Privacy policy"
            accessibilityHint="Opens in your browser"
            accessibilityRole="link"
            testID="about-privacy"
          >
            <Text style={styles.linkText}>Privacy</Text>
            <SymbolView name="chevron.right" tintColor="rgba(60,60,67,0.3)"
              resizeMode="scaleAspectFit" style={{ width: 12, height: 12 }} />
          </Pressable>
          <Pressable
            onPress={() => openPage(config.supportUrl)}
            style={styles.linkRow}
            accessibilityLabel="Support"
            accessibilityHint="Opens in your browser"
            accessibilityRole="link"
            testID="about-support"
          >
            <Text style={styles.linkText}>Support</Text>
            <SymbolView name="chevron.right" tintColor="rgba(60,60,67,0.3)"
              resizeMode="scaleAspectFit" style={{ width: 12, height: 12 }} />
          </Pressable>
          <View style={styles.row}>
            <Text style={styles.rowLabel}>Version</Text>
            <Text style={styles.rowValue}>{version}</Text>
          </View>
        </View>

        {state.signedIn && (
          <View>
            <Pressable onPress={onSignOut} disabled={busy} style={[styles.signOut, busy && styles.btnDisabled]}>
              <Text style={styles.signOutText}>Sign out</Text>
            </Pressable>
            <Pressable
              onPress={onDeleteAccount}
              disabled={busy}
              style={[styles.signOut, busy && styles.btnDisabled]}
              accessibilityLabel="Delete account"
              accessibilityRole="button"
              testID="delete-account"
            >
              <Text style={styles.signOutText}>Delete account</Text>
            </Pressable>
          </View>
        )}
      </ScrollView>
    </SafeAreaView>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  scroll: { paddingHorizontal: 20, paddingTop: 16, paddingBottom: 40, gap: 24 },
  title: { fontSize: 34, fontWeight: '700', letterSpacing: -0.5 },
  section: { gap: 8 },
  sectionTitle: { fontSize: 12, fontWeight: '700', letterSpacing: 1.2, opacity: 0.55, marginBottom: 6 },
  help: { fontSize: 13, opacity: 0.7, lineHeight: 18, marginBottom: 8 },
  btnPrimary: { flexDirection: 'row', alignItems: 'center', justifyContent: 'center', padding: 14, borderRadius: 12, backgroundColor: '#0A66C2', gap: 6 },
  btnPrimaryText: { color: '#fff', fontSize: 16, fontWeight: '600' },
  btnSecondary: { flexDirection: 'row', alignItems: 'center', justifyContent: 'center', padding: 14, borderRadius: 12, backgroundColor: '#fff', borderWidth: 1, borderColor: 'rgba(0,0,0,0.15)', gap: 6, marginTop: 10 },
  btnSecondaryText: { color: '#000', fontSize: 16, fontWeight: '600' },
  btnDisabled: { opacity: 0.5 },
  profile: { flexDirection: 'row', alignItems: 'center', gap: 14, padding: 16, borderRadius: 16, backgroundColor: 'rgba(127,127,127,0.06)' },
  profileAvatar: { width: 56, height: 56, borderRadius: 28, backgroundColor: '#0A66C2', alignItems: 'center', justifyContent: 'center' },
  profileInitials: { color: '#fff', fontSize: 22, fontWeight: '700' },
  profileName: { fontSize: 17, fontWeight: '600' },
  profileEmail: { fontSize: 13, opacity: 0.7, marginTop: 2 },
  profileSync: { fontSize: 12, color: '#22A06B', marginTop: 6, fontWeight: '500' },
  row: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center', paddingVertical: 12 },
  rowLabel: { fontSize: 15 },
  rowValue: { fontSize: 14, opacity: 0.6 },
  linkRow: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center', paddingVertical: 12 },
  linkText: { fontSize: 15, color: '#0A66C2' },
  signOut: { padding: 14, alignItems: 'center', marginTop: 8 },
  signOutText: { color: '#DC2626', fontSize: 15, fontWeight: '500' },
});
