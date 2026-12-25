// CardView — single full-card view used as one page of the Cards
// horizontal peek-carousel. Each card is its own self-contained screen
// (header has Edit on the right when this card is active; the parent
// carousel reads which card is centered and wires the Edit button to it).

import * as Linking from 'expo-linking';
import { useRouter } from 'expo-router';
import { useRef, useState } from 'react';
import {
  Alert, Image, Pressable, ScrollView, StyleSheet, Text, View, type LayoutChangeEvent,
} from 'react-native';
import { SymbolView, type SymbolViewProps } from 'expo-symbols';
import QRCode from 'react-native-qrcode-svg';
import { api, profileUrl } from '@/lib/api';
import { config } from '@/lib/config';
import { sharePNGFromBase64, shareVCard, shareLink } from '@/lib/share';
import { templateStyle } from '@/lib/templates';
import { trace } from '@/lib/telemetry';
import type { Card } from '@/lib/types';
import { buildVCard, onlineVCardURL } from '@/lib/vcard';

type Action = {
  id: string;
  symbol: SymbolViewProps['name'];
  label: string;
  a11y: string;
  onPress: () => void;
  disabled?: boolean;
  dimmed?: boolean;
};

/** What gives way when the card is `over` points too high for the page: first the photo moves up
 *  beside the logo, then it gets smaller, and last the QR code, which other phones have to scan.
 *  When that is not enough, for example with very large text, the page scrolls. */
export function cardSizes(over: number, qrMost: number) {
  let left = Math.max(0, Math.ceil(over));
  const give = (most: number) => {
    const part = Math.min(left, most);
    left -= part;
    return part;
  };
  return { up: give(44), photo: PHOTO - give(PHOTO - 64), qr: qrMost - give(qrMost - 180) };
}

export function CardView({
  card,
  qrMode,
  onQrModeChange,
  pageWidth,
  pageHeight,
  onSend,
}: {
  card: Card;
  qrMode: 'offline' | 'online';
  onQrModeChange: (m: 'offline' | 'online') => void;
  pageWidth: number;
  pageHeight: number;
  /** Try again to send a card that is not on the server yet. */
  onSend: () => void;
}) {
  const router = useRouter();
  const qrRef = useRef<View>(null);

  const tmpl = templateStyle(card.template, card.customColor);
  const accent = card.customColor || (tmpl.card.backgroundColor || '#0A66C2');
  const effectiveMode: 'offline' | 'online' = card.slug ? qrMode : 'offline';
  const qrPayload =
    effectiveMode === 'online' && card.slug
      ? onlineVCardURL(card.slug, { apiBase: config.apiBase })
      : buildVCard(card, {
          profileUrl: card.slug ? profileUrl(card.slug) : undefined,
        });
  const slugUrl = card.slug ? profileUrl(card.slug) : null;

  const primaryEmail = card.emails?.[0];
  const primaryPhone = card.phones?.[0];
  const websiteSocial = card.socials?.find(s => s.kind === 'website');
  const linkedinSocial = card.socials?.find(s => s.kind === 'linkedin');

  const onShare = () =>
    Alert.alert('Share contact', undefined, [
      { text: 'Share as vCard', onPress: () =>
          trace('share-vcard', { cardId: card.id, slug: card.slug, hasProfileUrl: !!slugUrl },
            () => shareVCard(card, slugUrl ?? undefined))
          .catch(e => Alert.alert('Share failed', String(e))) },
      { text: 'Share as QR image', onPress: () =>
          trace('share-qr', { cardId: card.id }, async () => {
            const { captureRef } = require('react-native-view-shot');
            const b64 = await captureRef(qrRef, { format: 'png', quality: 1, result: 'base64' });
            const safe = (card.name || 'qr').replace(/[^a-zA-Z0-9_-]+/g, '_');
            await sharePNGFromBase64(b64, `${safe}.png`, 'Share QR image');
          }).catch(e => Alert.alert('Share failed', String(e))) },
      ...(slugUrl ? [{ text: 'Share as link', onPress: () =>
          trace('share-link', { cardId: card.id, slugUrl },
            () => shareLink(card.name, slugUrl))
          .catch(e => Alert.alert('Share failed', String(e))) }] : []),
      { text: 'Cancel', style: 'cancel' as const },
    ]);

  const actions: Action[] = [];
  if (primaryPhone) actions.push({
    id: 'call', symbol: 'phone.fill', label: 'call', a11y: 'Call',
    onPress: () => Linking.openURL(`tel:${primaryPhone}`).catch(() => {}),
  });
  if (primaryEmail) actions.push({
    id: 'email', symbol: 'envelope.fill', label: 'mail', a11y: 'Email',
    onPress: () => Linking.openURL(`mailto:${primaryEmail}`).catch(() => {}),
  });
  actions.push({
    id: 'share', symbol: 'square.and.arrow.up', label: 'share', a11y: 'Share',
    onPress: onShare,
  });
  // Wallet button — installs whichever mode is currently selected.
  // The chip below the QR is the SINGLE point of mode choice. No
  // additional chooser at tap time (per founder feedback).
  actions.push({
    id: 'wallet', symbol: 'wallet.pass.fill',
    label: card.slug ? 'wallet' : card.refused ? 'not sent' : 'syncing',
    a11y: card.slug ? 'Wallet' : card.refused ? 'Not sent' : 'Syncing',
    dimmed: !card.slug,
    disabled: !card.slug && !!card.refused,
    onPress: () => {
      if (!card.slug) return onSend();
      const url = api.applePassUrl(card.slug, effectiveMode);
      trace('wallet-open', { cardId: card.id, slug: card.slug, mode: effectiveMode, url },
        () => Linking.openURL(url))
        .catch(e => Alert.alert('Could not open Wallet', String(e)));
    },
  });
  if (websiteSocial) actions.push({
    id: 'website', symbol: 'safari.fill', label: 'web', a11y: 'Website',
    onPress: () => Linking.openURL(websiteSocial.url).catch(() => {}),
  });
  if (linkedinSocial) actions.push({
    id: 'linkedin', symbol: 'link', label: 'linkedin', a11y: 'LinkedIn',
    onPress: () => Linking.openURL(linkedinSocial.url).catch(() => {}),
  });

  // The two parts with text are as high as the user's text size makes them. Until they are
  // measured: their heights at the normal text size.
  const [texts, setTexts] = useState({ who: 108, mode: 54 });
  const measure = (part: keyof typeof texts) => (e: LayoutChangeEvent) => {
    const { height } = e.nativeEvent.layout;
    setTexts(t => ({ ...t, [part]: height }));
  };
  const cardWidth = pageWidth - PAGE_PADDING * 2;
  const qrMost = Math.min(240, cardWidth - INSET_PAD * 2 - 28);
  const { up, photo, qr } = cardSizes(
    SPACES + (card.brandLogoUrl ? 4 : 0) + PHOTO + texts.who + qrMost + texts.mode - pageHeight, qrMost);
  const circle = { width: photo, height: photo, borderRadius: photo / 2 };

  // Choose readable foreground for the brand color. Light backgrounds
  // need dark text; dark backgrounds need white. Simple luminance check.
  const fgOnBrand = isLight(accent) ? '#0B0B0F' : '#FFFFFF';
  const fgOnBrandSoft = isLight(accent) ? 'rgba(0,0,0,0.65)' : 'rgba(255,255,255,0.80)';

  return (
    <ScrollView
      style={{ width: pageWidth, height: pageHeight }}
      contentContainerStyle={styles.page}
      alwaysBounceVertical={false}
    >
      {/* ONE unified branded card surface. Apple Wallet inspired: square
          frame (NOT rounded), big company logo badge top-left, photo
          medallion centered, name/title, action row, QR, mode chip all
          stack inside. */}
      <View style={[styles.cardSurface, { backgroundColor: accent, width: cardWidth }]}>
        {/* Top row — company logo badge (only when uploaded) */}
        <View style={styles.topRow}>
          {card.brandLogoUrl ? (
            <View style={styles.logoBadge}>
              <Image source={{ uri: card.brandLogoUrl }} style={styles.logoBadgeImg} resizeMode="contain" />
            </View>
          ) : null}
        </View>

        {/* Photo medallion */}
        <View style={[styles.medallionWrap, { marginTop: -6 - up }]}>
          {card.photoUrl ? (
            <Image source={{ uri: card.photoUrl }} style={[styles.medallion, circle]} />
          ) : (
            <View style={[styles.medallion, styles.medallionFallback, circle]}>
              <Text style={[styles.medallionInitial, { fontSize: 44 * photo / PHOTO }]} allowFontScaling={false}>
                {(card.name || '?').slice(0, 1).toUpperCase()}
              </Text>
            </View>
          )}
        </View>

        <View style={styles.texts} onLayout={measure('who')}>
          {/* Name + title on brand background */}
          <Text style={[styles.brandName, { color: fgOnBrand }]} numberOfLines={1}>
            {card.name || '(no name)'}
          </Text>
          {(card.title || card.company) && (
            <Text style={[styles.brandSub, { color: fgOnBrandSoft }]} numberOfLines={1}>
              {[card.title, card.company].filter(Boolean).join(' · ')}
            </Text>
          )}

          {/* Action row — translucent pills on brand color */}
          {actions.length > 0 && (
            <View style={styles.actionsRow}>
              {actions.map(a => (
                <Pressable
                  key={a.id}
                  onPress={a.onPress}
                  disabled={a.disabled}
                  accessibilityLabel={a.a11y}
                  accessibilityRole="button"
                  testID={`card-action-${a.id}`}
                  style={({ pressed }) => [styles.actionItem, { opacity: pressed ? 0.6 : 1 }]}
                >
                  <View style={[
                    styles.actionCircle,
                    { backgroundColor: isLight(accent) ? 'rgba(0,0,0,0.10)' : 'rgba(255,255,255,0.18)',
                      opacity: a.dimmed ? 0.4 : 1 },
                  ]}>
                    <SymbolView name={a.symbol} tintColor={fgOnBrand} resizeMode="scaleAspectFit"
                      weight="semibold" style={styles.actionSymbol} />
                  </View>
                  <Text style={[styles.actionLabel, { color: fgOnBrandSoft }]}>{a.label}</Text>
                </Pressable>
              ))}
            </View>
          )}
        </View>

        {/* QR inset — white panel sits inside the brand card */}
        <View ref={qrRef} collapsable={false} style={[styles.qrInset, { width: qr + 20, height: qr + 20 }]}>
          <QRCode value={qrPayload} size={qr} backgroundColor="#fff" />
        </View>

        <View style={styles.texts} onLayout={measure('mode')}>
          {/* Mode chip — translucent on brand */}
          {card.slug && (
            <View style={[styles.modeRow, { backgroundColor: isLight(accent) ? 'rgba(0,0,0,0.10)' : 'rgba(255,255,255,0.16)' }]}>
              <Pressable
                onPress={() => onQrModeChange('offline')}
                accessibilityLabel="Offline QR mode"
                style={[styles.modeChip, effectiveMode === 'offline' && { backgroundColor: '#fff' }]}
              >
                <Text style={[
                  styles.modeLabel,
                  { color: effectiveMode === 'offline' ? accent : fgOnBrandSoft },
                ]}>Offline</Text>
              </Pressable>
              <Pressable
                onPress={() => onQrModeChange('online')}
                accessibilityLabel="Online QR mode"
                style={[styles.modeChip, effectiveMode === 'online' && { backgroundColor: '#fff' }]}
              >
                <Text style={[
                  styles.modeLabel,
                  { color: effectiveMode === 'online' ? accent : fgOnBrandSoft },
                ]}>Online</Text>
              </Pressable>
            </View>
          )}
          <Text style={[styles.brandHint, { color: fgOnBrandSoft }]}>
            {effectiveMode === 'online'
              ? 'Recipient online → contact saves with your photo.'
              : 'Saves instantly, no network. No photo on saved contact.'}
          </Text>
        </View>
      </View>
    </ScrollView>
  );
}

/** Quick luminance check for picking dark vs light foreground on
 *  arbitrary brand background colors. Accepts #rrggbb. */
function isLight(hex: string): boolean {
  const s = hex.replace('#', '');
  if (s.length !== 6) return false;
  const r = parseInt(s.slice(0, 2), 16);
  const g = parseInt(s.slice(2, 4), 16);
  const b = parseInt(s.slice(4, 6), 16);
  // Rec. 709 luma
  return (0.2126 * r + 0.7152 * g + 0.0722 * b) > 160;
}

const PAGE_PADDING = 14;
const INSET_PAD = 16;
const PHOTO = 112;
/** The height of the page without the photo, the QR code and the two parts with text: page 4 + 8,
 *  card 18 + 12, logo row 44, photo -6 + 2, code 4 + 20, four gaps of 6. */
const SPACES = 130;

const styles = StyleSheet.create({
  page: { paddingHorizontal: PAGE_PADDING, paddingTop: 4, paddingBottom: 8, alignItems: 'center' },

  // The single unified card surface — Apple-Wallet-like with rounded
  // corners. Founder note: the SQUARE frame is the LOGO BADGE below,
  // not the card itself. The card keeps Wallet's rounded corners.
  cardSurface: {
    borderRadius: 24,
    paddingTop: 18,
    paddingHorizontal: INSET_PAD,
    paddingBottom: 12,
    alignItems: 'center',
    gap: 6,
    shadowColor: '#000',
    shadowOffset: { width: 0, height: 6 },
    shadowOpacity: 0.16,
    shadowRadius: 12,
    elevation: 5,
  },
  // 44×44 logo badge. Square frame stays. Shifted slightly right +
  // down with a small margin so the visual distance from the badge's
  // top edge to the card top equals the distance from the badge's
  // left edge to the card left (founder: 'equal distance').
  topRow: { width: '100%', flexDirection: 'row', alignItems: 'center', minHeight: 44 },
  logoBadge: {
    width: 44, height: 44, borderRadius: 0,
    backgroundColor: 'rgba(255,255,255,0.95)',
    alignItems: 'center', justifyContent: 'center',
    padding: 4,
    marginLeft: 4,
    marginTop: 4,
  },
  logoBadgeImg: { width: 36, height: 36 },

  // Medallion raised: it sits right under the logo row, or beside the logo (cardSizes).
  medallionWrap: { marginBottom: 2 },
  medallion: { borderWidth: 4, borderColor: '#fff' },
  medallionFallback: { backgroundColor: 'rgba(255,255,255,0.18)', alignItems: 'center', justifyContent: 'center' },
  medallionInitial: { color: '#fff', fontWeight: '700' },

  texts: { alignSelf: 'stretch', alignItems: 'center', gap: 6 },
  brandName: { fontSize: 21, fontWeight: '700', textAlign: 'center', letterSpacing: -0.3 },
  brandSub:  { fontSize: 13, textAlign: 'center', marginTop: -2 },

  actionsRow: { flexDirection: 'row', justifyContent: 'space-evenly', alignSelf: 'stretch', marginTop: 2 },
  actionItem: { alignItems: 'center', gap: 3, flexShrink: 1 },
  actionCircle: { width: 40, height: 40, borderRadius: 20, alignItems: 'center', justifyContent: 'center' },
  actionSymbol: { width: 18, height: 18 },
  actionLabel: { fontSize: 10, fontWeight: '500', textTransform: 'lowercase' },

  qrInset: {
    backgroundColor: '#fff',
    borderRadius: 14,
    padding: 10,
    alignItems: 'center',
    justifyContent: 'center',
    marginTop: 4,
  },

  modeRow: { flexDirection: 'row', gap: 4, alignSelf: 'center', borderRadius: 10, padding: 3, marginTop: 2 },
  modeChip: { paddingHorizontal: 14, paddingVertical: 6, borderRadius: 8 },
  modeLabel: { fontSize: 12, fontWeight: '600' },

  brandHint: { fontSize: 10, textAlign: 'center', marginTop: 1, paddingHorizontal: 6, opacity: 0.9 },
});
