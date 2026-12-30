import React, {useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState} from 'react';
import {
  ActivityIndicator,
  Clipboard,
  FlatList,
  Image,
  Linking,
  Modal,
  NativeScrollEvent,
  NativeSyntheticEvent,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';

import type {HeaderInfo} from '../App';
import {
  abortStation,
  compactStation,
  deleteStation,
  formatContextUsage,
  formatDataPointValue,
  getStation,
  decoderFor,
  getStationDataPoints,
  ImageDecoder,
  listDecoders,
  listProviders,
  mediaURL,
  modelAcceptsImages,
  resetStation,
  Station,
  StationDataPoint,
} from '../api';
import {allTurns, ChatState, Part, PendingPermission, PendingQuestion, Turn, turnText} from '../chat';
import {BackgroundJobs} from '../components/BackgroundJobs';
import {ChatImage} from '../components/ChatImage';
import {ChatVideo} from '../components/ChatVideo';
import {SailingSpinner} from '../components/SailingSpinner';
import {Icon} from '../components/Icon';
import {PixelField} from '../components/PixelField';
import {MONO, SANS} from '../fonts';
import {Attachment, MAX_ATTACHMENTS, pickImages} from '../imageAttach';
import {CodeBlockSegment, parseMarkdown, TableSegment, tableColumnWidths} from '../markdown';
import {platformConfirm} from '../platformConfirm';
import {Route} from '../routes';
import {Theme, useTheme} from '../theme';
import {QueuedMessage, useStationChat} from '../useStationChat';

type Styles = ReturnType<typeof makeStyles>;

// The composer grows with its wrapped text up to COMPOSER_MAX_LINES, then
// scrolls inside. Heights include the 1px border and vertical padding.
const COMPOSER_LINE_HEIGHT = 22;
const COMPOSER_PAD_V = 8;
const COMPOSER_MAX_LINES = 6;
const COMPOSER_MIN_HEIGHT = COMPOSER_LINE_HEIGHT + 2 * COMPOSER_PAD_V + 2;
const COMPOSER_MAX_HEIGHT = COMPOSER_MAX_LINES * COMPOSER_LINE_HEIGHT + 2 * COMPOSER_PAD_V + 2;

function clampComposerHeight(h: number): number {
  return Math.max(COMPOSER_MIN_HEIGHT, Math.min(COMPOSER_MAX_HEIGHT, Math.ceil(h)));
}

export function StationDetailScreen({
  stationId,
  onNavigate,
  onHeaderChange,
}: {
  stationId: number;
  onNavigate: (route: Route) => void;
  onHeaderChange: (info: HeaderInfo | null) => void;
}): React.JSX.Element {
  const theme = useTheme();
  const styles = useMemo(() => makeStyles(theme), [theme]);

  const [station, setStation] = useState<Station | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [draft, setDraft] = useState('');
  const composerRef = useRef<TextInput>(null);
  const [inputHeight, setInputHeight] = useState(COMPOSER_MIN_HEIGHT);
  // Images picked for the next message — offered when the station's model
  // takes image input (its /providers modalities), or when an image decode
  // model can describe them for it (the station's own, else the default).
  const [attachments, setAttachments] = useState<Attachment[]>([]);
  const [acceptsImages, setAcceptsImages] = useState(false);
  const [decoders, setDecoders] = useState<ImageDecoder[]>([]);
  const [picking, setPicking] = useState(false);

  // Native reports the text's height (padding included on Android) through
  // onContentSizeChange. react-native-web's version reads the textarea's
  // scrollHeight, which never drops below the box's current height — so on
  // the web the textarea is measured here instead, collapsed first so a
  // deleted line gives its height back.
  useLayoutEffect(() => {
    // Empty (just sent, or everything deleted) is always one line. Android
    // doesn't reliably fire onContentSizeChange when a multiline input is
    // cleared from code, so without this the box kept its last grown height.
    if (draft === '') {
      setInputHeight(COMPOSER_MIN_HEIGHT);
      return;
    }
    if (Platform.OS !== 'web') return;
    const el = composerRef.current as unknown as HTMLTextAreaElement | null;
    if (!el?.style) return;
    const prev = el.style.height;
    el.style.height = '0px';
    const h = el.scrollHeight + 2;
    el.style.height = prev;
    setInputHeight(clampComposerHeight(h));
  }, [draft]);

  const {
    state: chat,
    queue,
    jobs,
    cancelJob,
    removeQueued,
    send: sendWs,
    reset: resetChat,
    forceIdle,
    reconnect,
    replyPermission,
    replyQuestion,
    rejectQuestion,
    dismissError,
    hasMoreHistory,
    loadingOlder,
    loadOlder,
    trimHistory,
    listKey,
    refreshUsage,
  } = useStationChat(stationId);

  // The context gauge (ctx / limit) — kept current by the socket's live
  // `usage` events (see chat.ts's UsageInfo), no polling.
  const usage = chat.usage;

  // Ad hoc data points (Super Galleon Station Standard API) the owner chose
  // to surface on the top bar — see StationSettingsScreen for the toggle.
  // Polled independently of usage since a data point can update on its own
  // schedule regardless of chat activity.
  const [topBarPoints, setTopBarPoints] = useState<StationDataPoint[]>([]);
  useEffect(() => {
    const refreshPoints = () => {
      getStationDataPoints(stationId)
        .then(pts => setTopBarPoints(pts.filter(p => p.show_on_top_bar)))
        .catch(() => {
          // Data points are a nice-to-have status line, not worth surfacing as an error.
        });
    };
    refreshPoints();
    const interval = setInterval(refreshPoints, 15000);
    return () => clearInterval(interval);
  }, [stationId]);

  const [compacting, setCompacting] = useState(false);
  const doCompact = async () => {
    setCompacting(true);
    try {
      await compactStation(stationId);
      refreshUsage();
    } catch (err) {
      setError(String(err));
    } finally {
      setCompacting(false);
    }
  };

  // Stops a long-running or stuck in-flight turn — previously there was no
  // way to do this short of Reset, which also wipes history. Only makes
  // sense while chat.busy (there's nothing in-flight otherwise); opencode's
  // own turn-finished event flips chat.busy back off once the abort lands,
  // same as a normal reply completing.
  const [aborting, setAborting] = useState(false);
  const doAbort = async () => {
    setAborting(true);
    try {
      await abortStation(stationId);
    } catch (err) {
      setError(String(err));
    } finally {
      setAborting(false);
    }
  };

  // Force stop: same server abort, but not gated on chat.busy. busy only
  // turns on for prompts this client sent, so a run started before opening
  // the station (or from another client) left the stop button hidden.
  const doKill = async () => {
    try {
      await abortStation(stationId);
      forceIdle();
    } catch (err) {
      setError(String(err));
    }
  };

  // If the composer lost focus some other way while a reply was in flight
  // (e.g. the user manually dismissed the keyboard), jump focus back the
  // moment it finishes so they can immediately keep typing without reaching
  // for the input again. Sending itself no longer blurs it — see the
  // composer TextInput's blurOnSubmit={false}.
  const wasBusy = useRef(false);
  useEffect(() => {
    if (wasBusy.current && !chat.busy) {
      composerRef.current?.focus();
    }
    wasBusy.current = chat.busy;
  }, [chat.busy]);

  const refresh = useCallback(() => {
    setLoading(true);
    setError(null);
    getStation(stationId)
      .then(setStation)
      .catch(err => setError(String(err)))
      .finally(() => setLoading(false));
  }, [stationId]);

  // Whether this station's model takes images decides if the composer
  // offers the image picker at all. Any failure means no picker.
  const providerId = station?.provider_id;
  const modelId = station?.model_id;
  useEffect(() => {
    if (!providerId || !modelId) return;
    let cancelled = false;
    listProviders()
      .then(resp => {
        if (!cancelled) setAcceptsImages(modelAcceptsImages(resp, providerId, modelId));
      })
      .catch(() => {
        if (!cancelled) setAcceptsImages(false);
      });
    return () => {
      cancelled = true;
    };
  }, [providerId, modelId]);

  useEffect(() => {
    listDecoders()
      .then(res => setDecoders(res.decoders))
      .catch(() => setDecoders([]));
  }, [stationId]);
  const decoder = station ? decoderFor(station, decoders) : null;
  const canAttach = acceptsImages || decoder !== null;

  // Images can't be sent anywhere any more: drop the ones still picked.
  useEffect(() => {
    if (!canAttach) setAttachments([]);
  }, [canAttach]);

  const addImages = async () => {
    if (picking) return;
    setPicking(true);
    try {
      const picked = await pickImages(MAX_ATTACHMENTS - attachments.length);
      if (picked.length > 0) setAttachments(prev => [...prev, ...picked].slice(0, MAX_ATTACHMENTS));
    } catch (err) {
      setError(`Couldn't pick an image: ${String(err)}`);
    } finally {
      setPicking(false);
    }
  };

  useEffect(() => {
    refresh();
  }, [refresh]);

  const send = () => {
    const text = draft.trim();
    const files = canAttach ? attachments : [];
    if (!text && files.length === 0) return;
    setDraft('');
    setAttachments([]);
    // No local optimistic echo: the WS reliably echoes the user's own
    // message back (as a "user"-role turn) within tens of milliseconds, and
    // rendering directly from chat state (see allTurns) is what makes
    // restored history "just work" without a separate code path.
    sendWs(text, files.length > 0 ? files.map(({data, mime, name}) => ({data, mime, name})) : undefined);
  };

  // Web only (see the composer's onKeyPress).
  const onWebKeyPress = (e: any) => {
    const k = e.nativeEvent ?? e;
    if ((e.key ?? k.key) === 'Enter' && !k.shiftKey && !k.isComposing) {
      e.preventDefault?.();
      send();
    }
  };

  const doReset = async () => {
    try {
      setStation(await resetStation(stationId));
      resetChat();
      reconnect();
    } catch (err) {
      setError(String(err));
    }
  };

  const doDelete = async () => {
    try {
      await deleteStation(stationId);
      onNavigate({name: 'stations'});
    } catch (err) {
      setError(String(err));
    }
  };

  const confirmDelete = () => {
    platformConfirm('Delete station', `Delete station "${station?.name}"?`, 'Delete', doDelete);
  };

  const confirmReset = () => {
    platformConfirm(
      'Reset station',
      `Reset station "${station?.name}"? This clears its chat history.`,
      'Reset',
      doReset,
    );
  };

  // The "•••" header button opens this instead of running an action
  // directly — Compact/Reset/Delete are all at least somewhat consequential
  // (Reset/Delete already confirm on top of this), so they live behind one
  // deliberate tap-to-open-menu step rather than being one accidental mis-tap
  // away on the header itself.
  const [menuOpen, setMenuOpen] = useState(false);

  // Current context occupancy against the model's window ("7.1k / 12k") —
  // drops after a compaction — not a cumulative total-spent figure. The
  // server's tokens.ctx already includes cached tokens, which on a local
  // model are most of a multi-turn session's context. Computed at component
  // scope (not just inside the header effect below) so the ••• menu's
  // Compact row can show the same label.
  const contextLabel = formatContextUsage(usage);
  const compactLabel = compacting
    ? 'Compacting…'
    : contextLabel
    ? `Compact (${contextLabel} ctx)`
    : 'Compact';

  // Reports title/subtitle/actions up to App's single top bar instead of
  // rendering a second header block here — one screen, one header.
  useEffect(() => {
    if (!station) {
      onHeaderChange(null);
      return;
    }
    const indicator = station.reachable
      ? station.status === 'active'
        ? {color: theme.success, label: 'active'}
        : station.status === 'error'
        ? {color: theme.danger, label: 'error'}
        : {color: theme.textMuted, label: 'idle'}
      : {color: theme.danger, label: 'unreachable'};
    // The title always opens the top-bar/data config (it's the only way
    // there); compact/reset/delete are opt-in like everything else on the top bar
    // (see StationSettingsScreen's Top bar section).
    const optionalActions = [
      {key: 'compact' as const, label: compactLabel, onPress: doCompact},
      {key: 'kill' as const, label: 'Kill', onPress: doKill, destructive: true},
      {key: 'reset' as const, label: 'Reset', onPress: confirmReset},
      {key: 'delete' as const, label: 'Delete', onPress: confirmDelete, destructive: true},
    ].filter(a => station.top_bar_actions.includes(a.key));
    const badges = topBarPoints.map(p => ({label: p.label || p.key, value: formatDataPointValue(p.value, p.decimals)}));
    const showTokenCount = station.top_bar_actions.includes('tokens') && contextLabel !== null;
    onHeaderChange({
      title: station.name,
      indicator,
      accentColor: station.color,
      badges,
      tokenCount: showTokenCount ? contextLabel ?? undefined : undefined,
      onPress: () => onNavigate({name: 'stationSettings', id: stationId}),
      actions: [...optionalActions, {label: 'Actions', icon: 'kebab', onPress: () => setMenuOpen(true)}],
    });
    return () => onHeaderChange(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [station, contextLabel, compacting, topBarPoints, theme]);

  if (loading) {
    return (
      <View style={styles.center}>
        <ActivityIndicator color={theme.text} />
      </View>
    );
  }

  if (error || !station) {
    return (
      <View style={styles.center}>
        <Text style={styles.error}>{error ?? 'not found'}</Text>
      </View>
    );
  }

  return (
    <View style={styles.container}>
      {!station.reachable && (
        <Text style={styles.unreachableHint}>
          The model behind this station isn't responding — is it running?
        </Text>
      )}
      {station.directory ? <Text style={styles.directory}>{station.directory}</Text> : null}

      {chat.pendingPermission && (
        <PermissionPrompt
          styles={styles}
          permission={chat.pendingPermission}
          onReply={reply => replyPermission(chat.pendingPermission!.id, reply)}
        />
      )}
      {chat.pendingQuestion && (
        <QuestionPrompt
          // A fresh prompt per question: the selection must not carry over.
          key={`${chat.pendingQuestion.id}/${chat.pendingQuestion.index}`}
          styles={styles}
          theme={theme}
          question={chat.pendingQuestion}
          onReply={labels => replyQuestion(chat.pendingQuestion!.id, labels)}
          onReject={() => rejectQuestion(chat.pendingQuestion!.id)}
        />
      )}

      <View style={styles.chatArea}>
        <ChatList
          // Fresh list (scroll position, paging window) whenever the
          // transcript is rebuilt after a reconnect — see useStationChat's
          // resync.
          key={listKey}
          chat={chat}
          queue={queue}
          onRemoveQueued={removeQueued}
          hasMoreHistory={hasMoreHistory}
          loadingOlder={loadingOlder}
          onLoadOlder={loadOlder}
          onTrim={trimHistory}
          styles={styles}
          theme={theme}
        />
        {
          // Floated over the top of the chat rather than laid out above it:
          // an in-flow banner resized the list every time it came or went,
          // and the list's follow-the-bottom scroll reacting to each resize
          // could set the screen flashing while an error was up.
        }
        {(chat.notice || chat.error) && (
          <View style={styles.bannerOverlay}>
            {chat.notice && <Text style={styles.chatNotice}>{chat.notice}</Text>}
            {chat.error && (
              <View style={styles.chatErrorRow}>
                <Text style={styles.chatError} numberOfLines={4}>
                  {chat.error}
                </Text>
                <Pressable onPress={dismissError} accessibilityLabel="Dismiss error" hitSlop={8}>
                  <Icon name="close" size={14} color={theme.danger} />
                </Pressable>
              </View>
            )}
          </View>
        )}
      </View>

      <BackgroundJobs jobs={jobs} onCancel={cancelJob} theme={theme} />

      {queue.length > 0 && (
        <Text style={styles.queueBanner}>
          ⏳ {queue.length} message{queue.length > 1 ? 's' : ''}{' '}
          {queue.every(m => m.sent) ? 'waiting for the agent' : 'queued — sending…'}
        </Text>
      )}

      <View style={styles.composer}>
        {attachments.length > 0 && (
          <ScrollView
            horizontal
            showsHorizontalScrollIndicator={false}
            style={styles.attachRow}
            contentContainerStyle={styles.attachRowContent}>
            {attachments.map(a => (
              <View key={a.key} style={styles.attachThumb}>
                <Image source={{uri: a.uri}} style={styles.attachThumbImage} resizeMode="cover" />
                <Pressable
                  style={styles.attachRemove}
                  onPress={() => setAttachments(prev => prev.filter(x => x.key !== a.key))}
                  accessibilityLabel="Remove image"
                  hitSlop={8}>
                  <Icon name="close" size={12} color="#fff" />
                </Pressable>
              </View>
            ))}
          </ScrollView>
        )}
        <View style={styles.composerRow}>
          {canAttach && (
            <Pressable
              style={[styles.attachButton, attachments.length >= MAX_ATTACHMENTS && styles.attachButtonDisabled]}
              onPress={addImages}
              disabled={picking || attachments.length >= MAX_ATTACHMENTS}
              accessibilityLabel={
                acceptsImages ? 'Attach images' : `Attach images (described by ${decoder?.name ?? 'the decode model'})`
              }>
              {picking ? <ActivityIndicator color={theme.text} /> : <Icon name="image" size={18} color={theme.text} />}
            </Pressable>
          )}
          <TextInput
            ref={composerRef}
            style={[styles.composerInput, {height: inputHeight}]}
            value={draft}
            onChangeText={setDraft}
            placeholder="Prompt the station…"
            placeholderTextColor={theme.textMuted}
            // Grows with the wrapped text up to COMPOSER_MAX_LINES, then
            // scrolls inside (the web measures itself: see the layout effect
            // on draft).
            multiline
            onContentSizeChange={
              Platform.OS === 'web'
                ? undefined
                : e => setInputHeight(clampComposerHeight(e.nativeEvent.contentSize.height + 2))
            }
            // Enter still sends, as it did single-line. Native: submit
            // without blurring (submitBehavior isn't in RN 0.75's typings).
            // Web: a multiline textarea only submits when it also blurs, so
            // Enter is caught here instead; Shift+Enter keeps its newline.
            {...({submitBehavior: 'submit'} as object)}
            onKeyPress={Platform.OS === 'web' ? onWebKeyPress : undefined}
            onSubmitEditing={send}
            // A single-line TextInput defaults blurOnSubmit to true, so
            // without this, hitting send auto-dismisses the keyboard at the
            // exact instant the WS message goes out and the reply starts
            // streaming in — the resulting keyboard-close resize collided with
            // the new content landing and was a big part of the send-time
            // jank. Keeping the keyboard open (as most chat apps do) removes
            // that resize entirely.
            blurOnSubmit={false}
          />
          {
            // Always mounted (visibility/hit-testing toggled by chat.busy)
            // rather than conditionally rendered — mounting/unmounting this
            // button reflows the row (composerInput's flex width changes, plus
            // a fresh layout pass) at the same moment chat.busy flips on
            // send, compounding the same jank the keyboard fix above
            // addresses. Keeping it always present keeps that layout stable.
          }
          <Pressable
            style={[styles.stopButton, !chat.busy && styles.stopButtonHidden]}
            onPress={doAbort}
            disabled={aborting || !chat.busy}
            pointerEvents={chat.busy ? 'auto' : 'none'}>
            {aborting ? (
              <ActivityIndicator color={theme.primaryText} />
            ) : (
              <Icon name="stop" size={16} color={theme.primaryText} />
            )}
          </Pressable>
          {
            // Sending while busy no longer blocks — it queues (see
            // the server's queue — see useStationChat) instead of racing the in-flight
            // reply, matching how opencode's own CLI lets you type ahead.
            // No spinner here while the agent works (e.g. a long bash tool
            // call): it read as "your message is stuck sending". The Stop
            // button beside this and the reply's own progress show that.
          }
          <Pressable style={styles.sendButton} onPress={send}>
            {chat.busy && queue.length > 0 ? (
              <Text style={styles.sendButtonText}>Queue</Text>
            ) : (
              <Icon name="send" size={18} color={theme.primaryText} />
            )}
          </Pressable>
        </View>
      </View>

      <Modal visible={menuOpen} transparent animationType="fade" onRequestClose={() => setMenuOpen(false)}>
        <Pressable style={styles.menuBackdrop} onPress={() => setMenuOpen(false)}>
          {/* Swallow taps on the card itself so they don't fall through to
              the backdrop's dismiss handler. */}
          <Pressable style={styles.menuCard} onPress={() => {}}>
            <Pressable
              style={styles.menuRow}
              disabled={compacting}
              onPress={() => {
                setMenuOpen(false);
                doCompact();
              }}>
              <Text style={[styles.menuRowText, compacting && styles.menuRowTextDisabled]}>{compactLabel}</Text>
            </Pressable>
            <View style={styles.menuDivider} />
            <Pressable
              style={styles.menuRow}
              onPress={() => {
                setMenuOpen(false);
                doKill();
              }}>
              <Text style={[styles.menuRowText, styles.menuRowTextDestructive]}>Kill agent</Text>
            </Pressable>
            <View style={styles.menuDivider} />
            <Pressable
              style={styles.menuRow}
              onPress={() => {
                setMenuOpen(false);
                confirmReset();
              }}>
              <Text style={styles.menuRowText}>Reset</Text>
            </Pressable>
            <View style={styles.menuDivider} />
            <Pressable
              style={styles.menuRow}
              onPress={() => {
                setMenuOpen(false);
                confirmDelete();
              }}>
              <Text style={[styles.menuRowText, styles.menuRowTextDestructive]}>Delete</Text>
            </Pressable>
          </Pressable>
        </Pressable>
      </Modal>
    </View>
  );
}

// The web's list. `inverted` FlatList (InvertedChatList, used on native) is
// the usual chat-UI trick for "stick to bottom", but react-native-web's
// inverted implementation is flaky (janky wheel-scroll direction, unreliable
// auto-follow) — this instead renders in natural order
// and drives scrolling explicitly: `onContentSizeChange` fires whenever the
// content's height changes, which — critically — includes a reply's text
// growing in place as it streams in, not just new items being added to
// `feed`. That's paired with a near-bottom check (via onScroll) so a user
// who's scrolled up to reread history doesn't get yanked back down by
// incoming tokens; if they're already at/near the bottom, new data keeps
// them pinned there, which is the actual "stay focused on what's arriving"
// behavior wanted here.
function LinearChatList({
  chat,
  queue,
  onRemoveQueued,
  hasMoreHistory,
  loadingOlder,
  onLoadOlder,
  onTrim,
  onLongPress,
  styles,
  theme,
}: ChatListProps & {onLongPress: (text: string) => void}): React.JSX.Element {
  const listRef = useRef<FlatList>(null);
  const isNearBottom = useRef(true);
  // scrollToEnd computes the target offset from FlatList's own internal
  // content-size bookkeeping, which lags behind an in-place text update just
  // enough (especially on react-native-web) that a fast-streaming reply keeps
  // out-running it — each call lands slightly short of the true bottom, so
  // the newest token is perpetually just past the edge of the viewport.
  // Tracking the actual measured height here and scrolling straight to that
  // offset (not "end") avoids depending on that internal state at all.
  const contentHeight = useRef(0);
  const listHeight = useRef(0);
  // Mirrors isNearBottom into render state (only on actual crossings, not
  // every onScroll tick) so the floating "Jump to bottom" button can appear.
  const [showJumpToBottom, setShowJumpToBottom] = useState(false);
  // maintainVisibleContentPosition exists for the scroll-up pagination case
  // (keeping the viewport anchored when older turns are prepended above the
  // fold) — while near the bottom during a streaming reply, it was instead
  // fighting followBottom's own scrollToOffset calls over who controls the
  // scroll position, which is what produced the flashing/jumping. Only
  // enabling it once actually scrolled away from the bottom keeps the two
  // mechanisms from ever being active at the same time.
  const [pinnedNearBottom, setPinnedNearBottom] = useState(true);

  const allChatTurns = allTurns(chat);
  // A freshly-opened long chat laying out its entire history at once is what
  // produced the "scrolls all the way down" effect — most of that history
  // isn't visible yet anyway. Instead only the most recent page is mounted
  // (so there's barely anything to lay out and it's already at the bottom),
  // with older turns paged in from `chat` — already fully in memory from the
  // one-shot history fetch, no refetching — as the user scrolls up.
  const CHAT_PAGE_SIZE = 25;
  const [visibleCount, setVisibleCount] = useState(CHAT_PAGE_SIZE);
  const turns = allChatTurns.slice(-visibleCount);
  const hasMoreAbove = allChatTurns.length > visibleCount;
  // Guards the pagination trigger below so it fires once per "reached near
  // the top" event instead of on every one of onScroll's ~60-times-a-second
  // ticks while the user lingers up there — `maintainVisibleContentPosition`
  // re-anchors the scroll offset after each prepend, which without this
  // guard kept re-crossing the same threshold and could spiral into dozens
  // of state updates a second, each growing the render window further:
  // enough to visibly freeze the UI on a long history.
  const loadingMoreRef = useRef(false);

  // While a reply is streaming, content height grows (onContentSizeChange)
  // slightly before followBottom's scrollToOffset actually lands, so a raw
  // onScroll tick can catch a transient large distanceFromBottom for a
  // frame even though the view is (about to be) pinned to the bottom.
  // Committing pinnedNearBottom/showJumpToBottom straight from every tick
  // meant that blip flipped maintainVisibleContentPosition and the jump
  // button on and back off within milliseconds — that flicker was the
  // flashing. Debouncing the *state* updates (not isNearBottom.current,
  // which followBottom needs live) lets a one-tick blip get superseded by
  // the next tick's corrected value before it ever renders.
  const scrollSettleTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  // True from the moment a finger touches the list until its fling settles.
  // While streaming, every flush calls followBottom, so a user dragging up
  // from the bottom used to get yanked back down before they ever cleared
  // the 150px "near bottom" threshold — the list felt glued to the bottom.
  // Now any upward move by the user unpins immediately, and re-pinning
  // mid-gesture takes actually coming back to the very bottom.
  const userScrolling = useRef(false);
  const userScrollEndTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const lastOffsetY = useRef(0);
  const beginUserScroll = () => {
    if (userScrollEndTimer.current) clearTimeout(userScrollEndTimer.current);
    userScrolling.current = true;
  };
  // A drag that ends without a fling never fires onMomentumScrollEnd, so
  // the flag is dropped after a beat unless onMomentumScrollBegin claims it.
  const endDrag = () => {
    if (userScrollEndTimer.current) clearTimeout(userScrollEndTimer.current);
    userScrollEndTimer.current = setTimeout(() => {
      userScrolling.current = false;
    }, 250);
  };
  const endMomentum = () => {
    if (userScrollEndTimer.current) clearTimeout(userScrollEndTimer.current);
    userScrolling.current = false;
  };

  const handleScroll = (e: any) => {
    const {contentOffset, contentSize, layoutMeasurement} = e.nativeEvent;
    const distanceFromBottom = contentSize.height - (contentOffset.y + layoutMeasurement.height);
    // followBottom only ever scrolls down, so moving up is the user — a
    // touch gesture, or the wheel/scrollbar on web (which has no drag events).
    const movedUp = contentOffset.y < lastOffsetY.current - 1;
    lastOffsetY.current = contentOffset.y;
    const byUser = userScrolling.current || Platform.OS === 'web';
    // Keeps auto-follow (streaming replies pinning to the bottom) responsive
    // at a tight threshold — separate from the "Jump to bottom" button below,
    // which should only appear once you've actually scrolled away by a
    // decent amount, not the instant you nudge up a little.
    let nearBottom = distanceFromBottom < 150;
    if (movedUp && byUser) {
      nearBottom = false;
    } else if (userScrolling.current && !isNearBottom.current) {
      nearBottom = distanceFromBottom < 24;
    }
    isNearBottom.current = nearBottom;
    const scrolledUpAlot = distanceFromBottom > layoutMeasurement.height * 2;

    if (scrollSettleTimer.current) clearTimeout(scrollSettleTimer.current);
    scrollSettleTimer.current = setTimeout(() => {
      setPinnedNearBottom(prev => (prev === nearBottom ? prev : nearBottom));
      setShowJumpToBottom(prev => (prev === scrolledUpAlot ? prev : scrolledUpAlot));
    }, 120);

    if (contentOffset.y >= 400) {
      loadingMoreRef.current = false;
    } else if (hasMoreAbove && !loadingMoreRef.current) {
      loadingMoreRef.current = true;
      setVisibleCount(v => v + CHAT_PAGE_SIZE);
    } else if (!hasMoreAbove && hasMoreHistory && !loadingMoreRef.current) {
      // Every turn already in memory is mounted — the rest only exists
      // server-side (history is fetched a page at a time; see
      // useStationChat's loadOlder). The window is widened up front so the
      // fetched page is mounted the moment it lands above the current turns.
      loadingMoreRef.current = true;
      setVisibleCount(v => v + CHAT_PAGE_SIZE);
      onLoadOlder();
    }
  };

  // Coalesces same-frame followBottom triggers into one scrollToOffset call.
  // Right when a message is sent, onLayout (keyboard dismissing) and
  // onContentSizeChange (the new turn landing) can both fire within the same
  // frame — without this, each fired its own imperative scrollToOffset back
  // to back, which is what made sending a message visibly stutter/jump even
  // though ordinary mid-stream token arrival (only onContentSizeChange,
  // repeatedly, with a stable layout) stayed smooth.
  const followBottomScheduled = useRef(false);
  const followBottom = () => {
    if (!isNearBottom.current || followBottomScheduled.current) return;
    followBottomScheduled.current = true;
    requestAnimationFrame(() => {
      followBottomScheduled.current = false;
      // Not re-checking isNearBottom.current here on purpose: the content-size
      // growth that triggered this call can itself fire a stale onScroll tick
      // (contentSize already bigger, contentOffset not yet moved) that flips
      // isNearBottom.current to false as a resize artifact, not a real scroll
      // away — re-checking here aborted the follow, leaving the view stuck
      // just short of the bottom, which read as a stuck/flashing scroll when
      // sending a message. The decision to follow is locked in at the point
      // the content actually changed, above.
      listRef.current?.scrollToOffset({offset: contentHeight.current, animated: false});
    });
  };

  // History pages are small (a handful of messages), so the first one can
  // be shorter than the screen — then there's nothing to scroll, onScroll
  // never fires, and handleScroll's load-older trigger could never be
  // reached. Keep pulling older pages until the list overflows or the
  // server runs out. useStationChat's loadOlder ignores calls while a
  // fetch is in flight, so firing this on every size/layout change is safe.
  const fillViewport = () => {
    if (!hasMoreHistory || loadingOlder || hasMoreAbove) return;
    if (listHeight.current === 0 || contentHeight.current > listHeight.current) return;
    setVisibleCount(v => v + CHAT_PAGE_SIZE);
    onLoadOlder();
  };

  const jumpToBottom = () => {
    isNearBottom.current = true;
    setShowJumpToBottom(false);
    // setPinnedNearBottom(true) below disables maintainVisibleContentPosition
    // (see its own comment), but that only takes effect on the *next*
    // render — calling scrollToEnd() synchronously in this same tick raced
    // that state update, so maintainVisibleContentPosition was sometimes
    // still active and fighting the scroll, making the tap appear to do
    // nothing. Deferring to the next frame lets the render (and the prop
    // change) land first.
    setPinnedNearBottom(true);
    requestAnimationFrame(() => {
      // scrollToEnd (not the cached contentHeight offset followBottom uses)
      // for a one-off tap: it measures the list's actual current end rather
      // than relying on a height snapshot that can be a frame stale by the
      // time you tap, which is what made this land short/inconsistent. The
      // follow-up call after a beat corrects for any layout that was still
      // settling (e.g. a just-mounted paged-in row) when the first one fired.
      listRef.current?.scrollToEnd({animated: true});
      setTimeout(() => listRef.current?.scrollToEnd({animated: false}), 100);
    });
  };

  // Back to the newest history page once a long chat has piled up, while
  // idle at the bottom (see useTrimWhenIdle).
  useTrimWhenIdle(chat.busy, allChatTurns.length, () => isNearBottom.current, onTrim);

  // A stable useCallback rather than a fresh closure every render — a fresh
  // renderItem gives each cell a new element identity every time, which
  // would defeat TurnView's React.memo and bring back a re-render of every
  // mounted turn on each flush tick. The label lookup reads the latest turns
  // through a ref for the same reason.
  const turnsRef = useRef(turns);
  turnsRef.current = turns;
  const renderItem = useCallback(
    ({item, index}: {item: Turn; index: number}) => (
      <TurnView
        turn={item}
        showLabel={item.role === 'assistant' && turnsRef.current[index - 1]?.role !== 'assistant'}
        onLongPress={onLongPress}
        styles={styles}
        theme={theme}
      />
    ),
    [styles, theme, onLongPress],
  );

  return (
    <>
      <FlatList
        ref={listRef}
        style={styles.chat}
        showsVerticalScrollIndicator={false}
        data={turns}
        keyExtractor={turn => turn.messageID}
        renderItem={renderItem}
        contentContainerStyle={styles.chatContent}
        onScroll={handleScroll}
        onScrollBeginDrag={beginUserScroll}
        onScrollEndDrag={endDrag}
        onMomentumScrollBegin={beginUserScroll}
        onMomentumScrollEnd={endMomentum}
        scrollEventThrottle={16}
        // Keeps the viewport's visible content stable when older turns are
        // prepended by the pagination above, instead of the scroll position
        // jumping as the list grows above the fold — only while actually
        // scrolled away from the bottom (see pinnedNearBottom's comment for
        // why this can't also be active during bottom-follow).
        maintainVisibleContentPosition={pinnedNearBottom ? undefined : {minIndexForVisible: 0}}
        onContentSizeChange={(_w, h) => {
          contentHeight.current = h;
          followBottom();
          fillViewport();
        }}
        onLayout={e => {
          listHeight.current = e.nativeEvent.layout.height;
          followBottom();
          fillViewport();
        }}
        ListHeaderComponent={
          loadingOlder ? <ActivityIndicator style={styles.olderSpinner} size="small" color={theme.textMuted} /> : null
        }
        ListFooterComponent={<QueueView queue={queue} onRemoveQueued={onRemoveQueued} styles={styles} />}
        // Only a handful of turns need to be mounted at once; keeping these
        // small is what makes virtualization actually pay off on a long
        // history instead of just being FlatList's defaults. Bumped to the
        // full page size (see CHAT_PAGE_SIZE) rather than a flat 12: on a
        // freshly-mounted station (key={route.id} in App.tsx forces a full
        // remount per switch), followBottom's jump to the full page's
        // measured height could land past what a smaller initial render had
        // actually laid out yet, showing blank cells until virtualization
        // caught up — worse the taller the station's history.
        initialNumToRender={CHAT_PAGE_SIZE}
        maxToRenderPerBatch={8}
        windowSize={7}
        updateCellsBatchingPeriod={50}
        // removeClippedSubviews fights the frequent onContentSizeChange
        // updates during token streaming (every ~50ms) — its clip/unclip
        // recalculation races the layout update and cells flash in/out for
        // a frame, right at the bottom where the growing reply and
        // auto-scroll are both active. The mounted window is already small
        // (initialNumToRender/windowSize above), so the memory savings
        // aren't worth the flicker.
      />
      {showJumpToBottom && (
        <Pressable style={styles.jumpToBottomButton} onPress={jumpToBottom}>
          <Text style={styles.jumpToBottomText}>↓ Latest</Text>
        </Pressable>
      )}
    </>
  );
}

// What both lists take (see ChatList).
interface ChatListProps {
  chat: ChatState;
  queue: QueuedMessage[];
  onRemoveQueued: (id: string) => void;
  hasMoreHistory: boolean;
  loadingOlder: boolean;
  onLoadOlder: () => void;
  // Drops the transcript back to the newest history page (see
  // useStationChat's trimHistory).
  onTrim: () => void;
  styles: Styles;
  theme: Theme;
}

// Past this many turns in memory (history paged in while scrolling up, plus
// everything that arrived live), the transcript goes back to the newest
// history page as soon as the station is idle and you're at the bottom:
// what was dropped comes back from the server if you scroll up again. Only
// the open station's chat is ever held (each station's screen is remounted
// per visit), so this bounds the whole app's chat memory.
const MAX_TURNS_IN_MEMORY = 150;

function useTrimWhenIdle(busy: boolean, turnCount: number, atBottom: () => boolean, onTrim: () => void) {
  useEffect(() => {
    if (busy || turnCount <= MAX_TURNS_IN_MEMORY) return;
    // A beat later, so a reply that's only just finished has settled.
    const timer = setTimeout(() => {
      if (atBottom()) onTrim();
    }, 1500);
    return () => clearTimeout(timer);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- atBottom reads a ref
  }, [busy, turnCount, onTrim]);
}

// The messages waiting to go to the agent, below the transcript.
function QueueView({
  queue,
  onRemoveQueued,
  styles,
}: {
  queue: QueuedMessage[];
  onRemoveQueued: (id: string) => void;
  styles: Styles;
}): React.JSX.Element | null {
  if (queue.length === 0) return null;
  return (
    <View style={styles.queueList}>
      {queue.map(m => {
        // Tap removes it from the queue — for every app on this station,
        // since the queue lives on the server. Sent ones (opencode's already)
        // and ones the server has taken to send can't be taken back.
        const taken = m.sent || m.state === 'decoding' || m.state === 'sending';
        const urls = m.imageUrls ?? [];
        return (
          <Pressable
            key={m.id}
            style={styles.queuedItem}
            disabled={taken}
            onPress={() => onRemoveQueued(m.id)}
            accessibilityLabel={taken ? 'Message on its way to the agent' : 'Remove queued message'}>
            <View style={styles.queuedBadge}>
              <Text style={styles.queuedBadgeText}>
                {m.sent
                  ? '⏳ Sent · waiting for the agent'
                  : m.state === 'decoding'
                    ? '🖼 Describing images…'
                    : m.state === 'sending'
                      ? '⏳ Sending…'
                      : `${m.local ? '⏳ Waiting for connection' : '⏳ Queued'} · tap to remove`}
              </Text>
            </View>
            <View style={[styles.bubble, styles.bubbleYou, styles.bubbleQueued]}>
              {m.text ? (
                <Text style={styles.youText}>
                  <Text style={styles.promptMark}>{'› '}</Text>
                  {m.text}
                </Text>
              ) : null}
              {urls.length > 0 ? (
                <View style={styles.queuedThumbs}>
                  {urls.map((u, i) => (
                    <Image key={i} source={{uri: mediaURL(u)}} style={styles.queuedThumb} />
                  ))}
                </View>
              ) : m.images ? (
                <Text style={styles.youText}>
                  🖼 {m.images} image{m.images > 1 ? 's' : ''}
                </Text>
              ) : null}
            </View>
          </Pressable>
        );
      })}
    </View>
  );
}

// The native list: `inverted`, so the newest turn is item 0 and sits at
// scroll offset 0, the bottom of the screen. That is what keeps it steady:
// - At the bottom, a streaming reply grows from offset 0 and stays in view
//   with no scrolling at all — nothing chases the content, so nothing jumps
//   or flashes (the natural-order list had to scrollToOffset after every
//   size change, a frame behind).
// - Scrolled up, maintainVisibleContentPosition keeps what you're reading
//   in place while the reply below it grows or a new turn arrives (see
//   HOLD_POSITION).
// - Older history is appended at the far end (the top of the screen), which
//   doesn't move anything on screen, so it pages in with plain onEndReached.

// How far up (px) counts as scrolled away from the latest turn.
const DETACH_OFFSET = 16;

// maintainVisibleContentPosition anchors the first content child from
// minIndexForVisible on that reaches into view, and scrolls by however much
// that child moved. Child 0 is the list header (the queue), child 1 the
// newest turn (the reply streaming in), child 2 the turn before it.
//
// At the bottom: the header is the anchor and never moves, so nothing is
// compensated and a growing reply or a new turn stays in view.
const FOLLOW_LATEST = {minIndexForVisible: 0};
// Scrolled up: anchoring the streaming reply itself held nothing still. Its
// frame starts at the bottom edge (the list is inverted) and only its far
// end grows, so the text on screen slid up with every token. From child 2
// on, the anchor is a turn the reply pushes along, and the scroll moves
// with it: what you're reading stays put while the reply grows below.
const HOLD_POSITION = {minIndexForVisible: 2};

function InvertedChatList({
  chat,
  queue,
  onRemoveQueued,
  hasMoreHistory,
  loadingOlder,
  onLoadOlder,
  onTrim,
  onLongPress,
  styles,
  theme,
}: ChatListProps & {onLongPress: (text: string) => void}): React.JSX.Element {
  const listRef = useRef<FlatList<Turn>>(null);
  const turns = allTurns(chat);
  const data = useMemo(() => turns.slice().reverse(), [turns]);
  const dataRef = useRef(data);
  dataRef.current = data;

  const offset = useRef(0);
  const [showJump, setShowJump] = useState(false);
  const showJumpRef = useRef(false);
  const [detached, setDetached] = useState(false);
  const detachedRef = useRef(false);
  const handleScroll = useCallback((e: NativeSyntheticEvent<NativeScrollEvent>) => {
    const {contentOffset, layoutMeasurement} = e.nativeEvent;
    offset.current = contentOffset.y;
    const away = contentOffset.y > DETACH_OFFSET;
    if (away !== detachedRef.current) {
      detachedRef.current = away;
      setDetached(away);
    }
    // State only on crossings, not every tick.
    const far = contentOffset.y > layoutMeasurement.height * 0.75;
    if (far !== showJumpRef.current) {
      showJumpRef.current = far;
      setShowJump(far);
    }
  }, []);

  useTrimWhenIdle(chat.busy, turns.length, () => offset.current < 48, onTrim);

  const onEndReached = useCallback(() => {
    if (hasMoreHistory && !loadingOlder) onLoadOlder();
  }, [hasMoreHistory, loadingOlder, onLoadOlder]);

  // Stable across flushes (the label lookup reads the latest data through a
  // ref), so TurnView's memo skips every turn that didn't change.
  const renderItem = useCallback(
    ({item, index}: {item: Turn; index: number}) => (
      <TurnView
        turn={item}
        showLabel={item.role === 'assistant' && dataRef.current[index + 1]?.role !== 'assistant'}
        onLongPress={onLongPress}
        styles={styles}
        theme={theme}
      />
    ),
    [styles, theme, onLongPress],
  );

  return (
    <>
      <FlatList
        ref={listRef}
        style={styles.chat}
        showsVerticalScrollIndicator={false}
        inverted
        data={data}
        keyExtractor={turn => turn.messageID}
        renderItem={renderItem}
        contentContainerStyle={styles.chatContentInverted}
        onScroll={handleScroll}
        scrollEventThrottle={32}
        maintainVisibleContentPosition={detached ? HOLD_POSITION : FOLLOW_LATEST}
        onEndReached={onEndReached}
        onEndReachedThreshold={1.5}
        keyboardShouldPersistTaps="handled"
        // Inverted: the header sits at the bottom (the queue, after the
        // newest turn) and the footer at the top (older history loading).
        ListHeaderComponent={<QueueView queue={queue} onRemoveQueued={onRemoveQueued} styles={styles} />}
        ListFooterComponent={
          loadingOlder ? <ActivityIndicator style={styles.olderSpinner} size="small" color={theme.textMuted} /> : null
        }
        initialNumToRender={10}
        maxToRenderPerBatch={6}
        windowSize={9}
        updateCellsBatchingPeriod={50}
        // Clipping subviews makes cells blink in and out at the edges while
        // a reply streams; the mounted window is small enough without it.
        removeClippedSubviews={false}
      />
      {showJump && (
        <Pressable
          style={styles.jumpToBottomButton}
          onPress={() => listRef.current?.scrollToOffset({offset: 0, animated: true})}>
          <Text style={styles.jumpToBottomText}>↓ Latest</Text>
        </Pressable>
      )}
    </>
  );
}

// The transcript: the station-list constellation behind it, the list for
// the platform, and the long-press text sheet.
function ChatList(props: ChatListProps): React.JSX.Element {
  const {styles} = props;
  // Long-press on a turn opens its text in a sheet where it can be
  // highlighted/copied. In-place `selectable` Text wasn't enough: each
  // markdown paragraph is its own Text, and Android can't extend a
  // selection across them.
  const [selectionText, setSelectionText] = useState<string | null>(null);
  const List = Platform.OS === 'web' ? LinearChatList : InvertedChatList;
  return (
    <View style={styles.chatContainer}>
      <PixelField />
      <List {...props} onLongPress={setSelectionText} />
      <Modal
        visible={selectionText !== null}
        transparent
        animationType="fade"
        onRequestClose={() => setSelectionText(null)}>
        <Pressable style={styles.selectBackdrop} onPress={() => setSelectionText(null)}>
          <Pressable style={styles.selectCard} onPress={() => {}}>
            <ScrollView style={styles.selectScroll} showsVerticalScrollIndicator={false}>
              <Text selectable style={styles.selectText}>
                {selectionText}
              </Text>
            </ScrollView>
            <View style={styles.selectActions}>
              <Pressable
                style={styles.menuRow}
                onPress={() => {
                  Clipboard.setString(selectionText ?? '');
                  setSelectionText(null);
                }}>
                <Text style={styles.menuRowText}>Copy all</Text>
              </Pressable>
              <Pressable style={styles.menuRow} onPress={() => setSelectionText(null)}>
                <Text style={styles.menuRowText}>Close</Text>
              </Pressable>
            </View>
          </Pressable>
        </Pressable>
      </Modal>
    </View>
  );
}

// opencode pauses this session's entire agent loop until answered — there is
// no timeout and no other way to unstick it (this was the "stuck on read"
// report: a tool needed permission and nothing was ever surfacing it or
// letting the user respond).
function PermissionPrompt({
  permission,
  onReply,
  styles,
}: {
  permission: PendingPermission;
  onReply: (reply: 'once' | 'always' | 'reject') => void;
  styles: Styles;
}): React.JSX.Element {
  return (
    <View style={styles.permissionBox}>
      <Text style={styles.permissionTitle}>Permission requested: {permission.permission}</Text>
      {permission.patterns.length > 0 && (
        <Text style={styles.permissionPatterns} numberOfLines={3}>
          {permission.patterns.join(', ')}
        </Text>
      )}
      <View style={styles.permissionActions}>
        <Pressable style={styles.permissionButton} onPress={() => onReply('once')}>
          <Text style={styles.permissionButtonText}>Allow once</Text>
        </Pressable>
        <Pressable style={styles.permissionButton} onPress={() => onReply('always')}>
          <Text style={styles.permissionButtonText}>Always allow</Text>
        </Pressable>
        <Pressable
          style={[styles.permissionButton, styles.permissionDeny]}
          onPress={() => onReply('reject')}>
          <Text style={styles.permissionButtonText}>Deny</Text>
        </Pressable>
      </View>
    </View>
  );
}

// opencode's separate AskUserQuestion-style tool — structurally like a
// permission request (pauses the agent loop until answered) but a distinct
// mechanism/API (question.asked, not permission.asked — see
// server/opencode/client.go). Was previously not surfaced anywhere at all,
// so answering it was impossible from the app ("the question tool isn't
// passing back through"). Selecting an option only highlights it — nothing
// sends until Submit is pressed, single- or multi-select alike (the
// original single-select-submits-instantly behavior was too easy to
// mis-tap). When the question allows it (`custom`), an "Other…" option
// reveals a free-text field whose contents count as one more answer.
function QuestionPrompt({
  question,
  onReply,
  onReject,
  styles,
  theme,
}: {
  question: PendingQuestion;
  onReply: (labels: string[]) => void;
  onReject: () => void;
  styles: Styles;
  theme: Theme;
}): React.JSX.Element {
  const [selected, setSelected] = useState<string[]>([]);
  const [customActive, setCustomActive] = useState(false);
  const [customText, setCustomText] = useState('');

  const toggleOption = (label: string) => {
    if (question.multiple) {
      setSelected(prev => (prev.includes(label) ? prev.filter(l => l !== label) : [...prev, label]));
    } else {
      setSelected([label]);
      setCustomActive(false);
    }
  };

  const toggleCustom = () => {
    if (question.multiple) {
      setCustomActive(a => !a);
    } else {
      setCustomActive(true);
      setSelected([]);
    }
  };

  const trimmedCustom = customText.trim();
  const answers = customActive && trimmedCustom ? [...selected, trimmedCustom] : selected;
  const canSubmit = answers.length > 0;
  const total = question.questions.length;
  const title = [question.header, total > 1 ? `(${question.index + 1} of ${total})` : '']
    .filter(Boolean)
    .join(' ');
  const last = question.index + 1 >= total;

  return (
    <View style={styles.permissionBox}>
      {title ? <Text style={styles.permissionTitle}>{title}</Text> : null}
      <Text style={styles.permissionPatterns}>{question.question}</Text>
      <View style={styles.questionOptions}>
        {question.options.map(opt => (
          <Pressable
            key={opt.label}
            style={[styles.questionOption, selected.includes(opt.label) && styles.questionOptionSelected]}
            onPress={() => toggleOption(opt.label)}>
            <Text style={styles.questionOptionLabel}>{opt.label}</Text>
            {opt.description ? <Text style={styles.questionOptionDesc}>{opt.description}</Text> : null}
          </Pressable>
        ))}
        {question.custom && (
          <Pressable
            style={[styles.questionOption, customActive && styles.questionOptionSelected]}
            onPress={toggleCustom}>
            <Text style={styles.questionOptionLabel}>Other…</Text>
          </Pressable>
        )}
      </View>
      {customActive && (
        <TextInput
          style={styles.questionCustomInput}
          value={customText}
          onChangeText={setCustomText}
          placeholder="Type your own answer"
          placeholderTextColor={theme.textMuted}
          autoFocus
        />
      )}
      <View style={styles.permissionActions}>
        <Pressable
          style={[styles.permissionButton, !canSubmit && styles.permissionButtonDisabled]}
          disabled={!canSubmit}
          onPress={() => onReply(answers)}>
          <Text style={styles.permissionButtonText}>{last ? 'Submit' : 'Next'}</Text>
        </Pressable>
        <Pressable style={[styles.permissionButton, styles.permissionDeny]} onPress={onReject}>
          <Text style={styles.permissionButtonText}>Dismiss</Text>
        </Pressable>
      </View>
    </View>
  );
}

// Mirrors the TUI's thinking() (tui/internal/ui/sail.go): an in-flight
// reply is "thinking" while its latest part is reasoning, or before anything
// has streamed at all.
function isThinking(turn: Turn): boolean {
  for (let i = turn.partOrder.length - 1; i >= 0; i--) {
    const part = turn.parts[turn.partOrder[i]];
    if (!part || part.kind === 'step-finish') continue;
    return part.kind === 'reasoning';
  }
  return true;
}

// Memoized: without this, every mounted bubble re-renders on every 150ms WS
// flush tick (see useStationChat's FLUSH_INTERVAL_MS comment) even though
// only the actively-streaming turn's data actually changed — chat.ts's
// updateTurn/upsertPart copy-on-write only the touched turn, so `turn`'s
// reference is a reliable "did this one actually change" signal.
const TurnView = React.memo(function TurnView({
  turn,
  showLabel,
  onLongPress,
  styles,
  theme,
}: {
  turn: Turn;
  // The "◆ badger" label: on the first of a run of agent turns.
  showLabel: boolean;
  onLongPress: (text: string) => void;
  styles: Styles;
  theme: Theme;
}): React.JSX.Element | null {
  const handleLongPress = () => {
    const text = turnText(turn);
    if (text) onLongPress(text);
  };
  if (turn.role === 'user') {
    // Messages the server queue sent together arrive as one user message
    // with a text part each — one bubble per part, as they were typed. A
    // synthetic user turn (e.g. context carried over from the previous
    // session) has a notice part instead, shown as a chip. Empty parts
    // render nothing, so an empty turn takes no space. Images: the user's
    // attachments on their side, or — on a synthetic turn, like opencode's
    // "Image generation" notice — one it made, on the agent's side.
    const synthetic = turn.partOrder.some(id => turn.parts[id]?.kind === 'notice');
    return (
      <>
        {turn.partOrder.map(id => {
          const part = turn.parts[id];
          if (part.kind === 'image' || part.kind === 'video') {
            return (
              <View key={id} style={[styles.bubble, synthetic ? styles.bubbleAssistant : styles.bubbleYou]}>
                {part.kind === 'image' ? (
                  <ChatImage url={part.url} name={part.name} mime={part.mime} theme={theme} />
                ) : (
                  <ChatVideo url={part.url} name={part.name} theme={theme} />
                )}
              </View>
            );
          }
          if (part.kind === 'decoded') {
            return <DecodedNote key={id} text={part.text} name={part.name} styles={styles} />;
          }
          if (part.kind === 'notice' && part.text) {
            return (
              <View key={id} style={[styles.bubble, styles.bubbleAssistant]}>
                <Text style={styles.chip}>⚙ {part.text}</Text>
              </View>
            );
          }
          return part.kind === 'text' && part.text ? (
            <Pressable
              key={id}
              style={[styles.bubble, styles.bubbleYou]}
              onLongPress={() => onLongPress(part.text)}>
              <Text style={styles.youText}>
                <Text style={styles.promptMark}>{'› '}</Text>
                {part.text}
              </Text>
            </Pressable>
          ) : null;
        })}
      </>
    );
  }
  // Compaction is explicit now: the server sends a turn holding just a
  // `compaction` part (chat.ts maps it to a "Compacting…" / "Conversation
  // compacted" / "Compaction failed" notice). A turn of nothing but notices
  // like that is a marker, shown as a chip rather than a reply bubble.
  const notices = turn.partOrder.map(id => turn.parts[id]);
  if (notices.length > 0 && notices.every(p => p.kind === 'notice')) {
    return (
      <View style={[styles.bubble, styles.bubbleAssistant]}>
        {notices.map(p => (
          <Text key={p.id} style={styles.chip}>
            ⚙ {p.kind === 'notice' ? p.text : ''}
          </Text>
        ))}
      </View>
    );
  }
  // The agent's reply sits straight on the background, no bubble. While it
  // streams, the text part it's writing ends in a cursor.
  const cursorPart = turn.done ? null : streamingTextPart(turn);
  return (
    <Pressable style={styles.agentTurn} onLongPress={handleLongPress}>
      {showLabel && <Text style={styles.agentLabel}>◆ badger</Text>}
      {turn.partOrder.map(id => (
        <PartView
          key={id}
          part={turn.parts[id]}
          turnDone={turn.done}
          cursor={id === cursorPart}
          styles={styles}
          theme={theme}
        />
      ))}
      {/* Sits on its own line at the tail of the bubble, but only while the
          model is thinking — not while it streams its answer or a tool runs,
          which show their own progress. */}
      {!turn.done && isThinking(turn) && <SailingSpinner />}
    </Pressable>
  );
});

// The id of the text part a live turn is writing: its last part, if that's
// text (not reasoning or a tool call).
function streamingTextPart(turn: Turn): string | null {
  for (let i = turn.partOrder.length - 1; i >= 0; i--) {
    const part = turn.parts[turn.partOrder[i]];
    if (!part || part.kind === 'step-finish') continue;
    return part.kind === 'text' ? part.id : null;
  }
  return null;
}

// The model's thinking: shown as it streams, then folded to one line once
// the turn is done (tap to unfold).
function ReasoningView({text, live, styles}: {text: string; live: boolean; styles: Styles}): React.JSX.Element {
  const [open, setOpen] = useState(false);
  const shown = live || open;
  return (
    <Pressable
      style={styles.reasoningBox}
      onPress={() => setOpen(o => !o)}
      disabled={live}
      accessibilityLabel={shown ? 'Hide the thinking' : 'Show the thinking'}>
      <Text style={styles.reasoningLabel}>
        {live ? '▾ thinking' : open ? '▾ thought' : '▸ thought'}
      </Text>
      <Text style={styles.reasoningText} numberOfLines={shown ? undefined : 1}>
        {text}
      </Text>
    </Pressable>
  );
}

// What an image decode model saw in the image above it — the text the
// station's model got in its place. Collapsed to one line until tapped.
function DecodedNote({text, name, styles}: {text: string; name?: string; styles: Styles}): React.JSX.Element {
  const [open, setOpen] = useState(false);
  return (
    <Pressable
      style={[styles.bubble, styles.bubbleAssistant, styles.decodedNote]}
      onPress={() => setOpen(o => !o)}
      accessibilityLabel={open ? 'Hide the image description' : 'Show the image description'}>
      <Text style={styles.chip}>
        🖼 Seen by {name || 'the image decode model'} {open ? '▾' : '▸'}
      </Text>
      <Text style={styles.decodedText} numberOfLines={open ? undefined : 2}>
        {text}
      </Text>
    </Pressable>
  );
}

const PartView = React.memo(function PartView({
  part,
  turnDone,
  cursor,
  styles,
  theme,
}: {
  part: Part;
  turnDone: boolean;
  // Ends the text in a cursor: it's the part still streaming in.
  cursor: boolean;
  styles: Styles;
  theme: Theme;
}): React.JSX.Element | null {
  switch (part.kind) {
    case 'reasoning':
      if (!part.text) return null;
      return <ReasoningView text={part.text} live={!turnDone} styles={styles} />;
    case 'text':
      if (!part.text) return null;
      return <MarkdownText text={part.text} cursor={cursor} styles={styles} theme={theme} />;
    case 'tool':
      return <ToolPartView part={part} styles={styles} />;
    case 'file':
      return <Text style={styles.chip}>📄 {part.label}</Text>;
    case 'subtask':
      return <Text style={styles.chip}>↳ {part.label}</Text>;
    case 'notice':
      return <Text style={styles.notice}>{part.text}</Text>;
    case 'image':
      return <ChatImage url={part.url} name={part.name} mime={part.mime} theme={theme} />;
    case 'video':
      return <ChatVideo url={part.url} name={part.name} theme={theme} />;
    case 'decoded':
      return <Text style={styles.notice}>{part.text}</Text>;
    case 'step-finish':
      return null;
    default:
      return null;
  }
});

function runStyle(run: {code: boolean; bold: boolean; italic: boolean}, styles: Styles) {
  return [
    run.code && styles.inlineCode,
    run.bold && styles.boldText,
    run.italic && styles.italicText,
  ];
}

const InlineRuns = React.memo(function InlineRuns({
  runs,
  styles,
}: {
  runs: {code: boolean; bold: boolean; italic: boolean; value: string; href?: string}[];
  styles: Styles;
}): React.JSX.Element {
  return (
    <>
      {runs.map((run, j) =>
        run.href ? (
          <Text
            key={j}
            style={[runStyle(run, styles), styles.linkText]}
            accessibilityRole="link"
            onPress={() => {
              Linking.openURL(run.href!).catch(() => {});
            }}>
            {run.value}
          </Text>
        ) : (
          <Text key={j} style={runStyle(run, styles)}>
            {run.value}
          </Text>
        ),
      )}
    </>
  );
});

// Renders a full (small-subset) markdown document: headings, list items,
// paragraphs with bold/italic/inline-code, and fenced code blocks with basic
// token-colored syntax highlighting (monospace, horizontally scrollable so
// long lines don't force-wrap or blow out the bubble width) — replaces what
// used to be a literal wall of backticks and markdown source characters.
function MarkdownText({
  text,
  cursor,
  styles,
  theme,
}: {
  text: string;
  cursor?: boolean;
  styles: Styles;
  theme: Theme;
}): React.JSX.Element {
  // Memoized on `text`: during active streaming this still reparses on
  // every flush tick (the text itself changes), but it skips redoing the
  // full heading/list/code-block/table scan for every *other*, already-
  // finished message in the chat that re-renders for unrelated reasons
  // (parent state changes, theme, etc.) — those don't need reparsing at all
  // since their text hasn't changed.
  const segments = useMemo(() => parseMarkdown(text), [text]);
  const codeTokenStyles = useMemo(() => codeTokenStyleMap(theme), [theme]);
  // The streaming cursor rides on the end of the last line of text (not
  // after a code block or table, which have their own frames).
  const last = segments.length - 1;
  const tail = (i: number) => (cursor && i === last ? <Text style={styles.cursor}>▋</Text> : null);
  return (
    <>
      {segments.map((seg, i) => {
        switch (seg.kind) {
          case 'code-block':
            return <CodeBlockView key={i} seg={seg} styles={styles} theme={theme} codeTokenStyles={codeTokenStyles} />;
          case 'table':
            return <TableView key={i} seg={seg} styles={styles} />;
          case 'heading':
            return (
              <Text key={i} style={[styles.assistantText, styles.heading, HEADING_STYLES[seg.level] ?? null]}>
                <InlineRuns runs={seg.runs} styles={styles} />
                {tail(i)}
              </Text>
            );
          case 'list-item':
            return (
              <View key={i} style={[styles.listItemRow, {paddingLeft: 4 + seg.depth * 18}]}>
                <Text style={[styles.assistantText, styles.listBullet, seg.ordered && styles.listNumber]}>
                  {seg.number !== null ? `${seg.number}.` : LIST_BULLETS[seg.depth % LIST_BULLETS.length]}
                </Text>
                <Text style={[styles.assistantText, styles.listItemText]}>
                  <InlineRuns runs={seg.runs} styles={styles} />
                  {tail(i)}
                </Text>
              </View>
            );
          case 'paragraph':
          default:
            return (
              <Text key={i} style={styles.assistantText}>
                <InlineRuns runs={seg.runs} styles={styles} />
                {tail(i)}
              </Text>
            );
        }
      })}
    </>
  );
}

// Collapsed line cap for a code block before "Show more" appears — without
// this a single long ```bash output rendered with no height limit could grow
// to dominate the whole chat FlatList row (see ToolPartView's numberOfLines
// truncation above, which this mirrors).
const CODE_BLOCK_COLLAPSED_LINES = 12;
const CODE_LINE_HEIGHT = 20;

// Spread onto the content *inside* a horizontal ScrollView that sits in the
// assistant bubble. The bubble is a Pressable (long-press to select), so a
// touch on the scroller's content otherwise bubbles up and makes the bubble
// the JS responder — and on Android the JS responder's native view
// intercepts every MOVE for its subtree (JSResponderHandler), cancelling the
// child ScrollView. The swipe only worked when it beat the async responder
// grant, i.e. barely. Claiming the responder here, below the ScrollView,
// leaves the ScrollView free to intercept the horizontal drag (it's an
// ancestor of this view, so it gets first pick), and the chat list above
// still takes vertical drags the same way.
const CLAIM_TOUCH = {
  onStartShouldSetResponder: () => true,
  onResponderTerminationRequest: () => true,
} as const;

const CodeBlockView = React.memo(function CodeBlockView({
  seg,
  styles,
  theme,
  codeTokenStyles,
}: {
  seg: CodeBlockSegment;
  styles: Styles;
  theme: Theme;
  codeTokenStyles: Record<string, object>;
}): React.JSX.Element {
  const [expanded, setExpanded] = useState(false);
  const [copied, setCopied] = useState(false);
  const lineCount = seg.code.split('\n').length;
  const showToggle = lineCount > CODE_BLOCK_COLLAPSED_LINES;

  const copy = () => {
    Clipboard.setString(seg.code);
    setCopied(true);
    setTimeout(() => setCopied(false), 1500);
  };

  return (
    <View style={styles.codeBlock}>
      <View style={styles.codeBlockHeader}>
        {seg.lang ? <Text style={styles.codeLang}>{seg.lang}</Text> : <View style={styles.codeLangSpacer} />}
        <Pressable style={styles.codeCopyButton} onPress={copy} accessibilityLabel="Copy code">
          {copied ? (
            <Text style={styles.codeCopiedText}>Copied</Text>
          ) : (
            <Icon name="copy" size={14} color={theme.textMuted} />
          )}
        </Pressable>
      </View>
      <View style={expanded ? styles.codeScrollExpanded : styles.codeScrollClamped}>
        <ScrollView
          horizontal
          showsHorizontalScrollIndicator={false}
          // Nested inside the chat's vertical FlatList - without this,
          // Android's gesture arbitration can give the outer list the touch
          // stream entirely, so a horizontal swipe on a code block never
          // actually scrolls it. A *vertical* ScrollView here too (to make
          // the expanded height interactively scrollable) was tried and
          // reverted — nesting a vertical scroller inside a FlatList row
          // fought the outer list for scroll/gesture control, breaking
          // auto-follow-to-bottom during streaming and causing visible
          // jumping. maxHeight + overflow:hidden below still caps the
          // height either way; content past that cap just isn't reachable
          // by scrolling — use the copy button for the rest.
          nestedScrollEnabled
          directionalLockEnabled>
          <View {...CLAIM_TOUCH}>
            <Text style={styles.codeText}>
              {seg.tokens.map((tok, j) => (
                <Text key={j} style={codeTokenStyles[tok.type]}>
                  {tok.text}
                </Text>
              ))}
            </Text>
          </View>
        </ScrollView>
      </View>
      {showToggle && (
        <Text style={styles.toolToggle} onPress={() => setExpanded(e => !e)}>
          {expanded ? 'Show less' : 'Show more'}
        </Text>
      )}
    </View>
  );
});

// A markdown table as a spreadsheet-style grid: bold header row on a tinted
// band, hairline gridlines, and every column one fixed width shared by all
// rows (see tableColumnWidths) so the cells line up. Long cells wrap inside
// their capped column, and a table wider than the bubble scrolls sideways
// the same way a code block does.
const TableView = React.memo(function TableView({
  seg,
  styles,
}: {
  seg: TableSegment;
  styles: Styles;
}): React.JSX.Element {
  const widths = useMemo(() => tableColumnWidths(seg, {charWidth: 7.6, padding: 20}), [seg]);
  const renderRow = (cells: TableSegment['header'], header: boolean, key: number | string, last: boolean) => (
    <View key={key} style={[styles.tableRow, header && styles.tableHeaderRow, last && styles.tableRowLast]}>
      {cells.map((runs, c) => (
        <View
          key={c}
          style={[styles.tableCell, {width: widths[c]}, c === cells.length - 1 && styles.tableCellLast]}>
          <Text style={[styles.tableText, header && styles.boldText, {textAlign: seg.align[c]}]}>
            <InlineRuns runs={runs} styles={styles} />
          </Text>
        </View>
      ))}
    </View>
  );
  return (
    <ScrollView
      horizontal
      showsHorizontalScrollIndicator={false}
      nestedScrollEnabled
      directionalLockEnabled
      style={styles.tableScroll}>
      {/* CLAIM_TOUCH is what actually lets this scroll — see its comment. */}
      <View style={styles.table} {...CLAIM_TOUCH}>
        {renderRow(seg.header, true, 'h', seg.rows.length === 0)}
        {seg.rows.map((row, r) => renderRow(row, false, r, r === seg.rows.length - 1))}
      </View>
    </ScrollView>
  );
});

function codeTokenStyleMap(theme: Theme): Record<string, object> {
  return {
    plain: {},
    keyword: {color: theme.danger, fontWeight: '700'},
    string: {color: theme.success},
    comment: {color: theme.textMuted, fontStyle: 'italic'},
    number: {color: theme.primary},
  };
}

// List markers by nesting depth: a disc, a circle, a small square.
const LIST_BULLETS = ['•', '◦', '▪'];

// Headings step up in size from the body text; the accent color marks them
// too.
const HEADING_STYLES: Record<number, object> = {
  1: {fontSize: 23, lineHeight: 30, fontWeight: '700', letterSpacing: -0.5},
  2: {fontSize: 20, lineHeight: 27, fontWeight: '700', letterSpacing: -0.35},
  3: {fontSize: 17, lineHeight: 24, fontWeight: '600', letterSpacing: -0.2},
};

// Long unbroken lines (a path, a URL, single-line output with no spaces)
// used to overflow the bubble horizontally instead of wrapping — same root
// cause as the header-overflow bug fixed earlier (a flex child needs
// minWidth:0 to actually shrink/wrap instead of forcing its container
// wider), fixed on toolBox/toolOutput/toolError below. The numberOfLines
// clipping is also now tap-to-expand instead of a silent permanent cutoff.
// The command/args a tool call was invoked with — arrives in `state.input`
// from the very start (it's needed to invoke the tool at all), unlike
// `title`/`output` which some tools only fill in once running/completed.
// Was already captured into Part.input by chat.ts's partFromRaw, but never
// rendered anywhere, so a pending/running call showed nothing but the bare
// tool name ("pending bash") with no indication of what it was actually
// about to run.
function formatToolInput(input: unknown): string | null {
  if (input == null) return null;
  if (typeof input === 'object' && 'command' in (input as Record<string, unknown>)) {
    const command = (input as Record<string, unknown>).command;
    if (typeof command === 'string') return command;
  }
  try {
    return JSON.stringify(input);
  } catch {
    return null;
  }
}

function ToolPartView({part, styles}: {part: Extract<Part, {kind: 'tool'}>; styles: Styles}): React.JSX.Element {
  const [expanded, setExpanded] = useState(false);
  // A terminal-style status glyph: done, failed, or still going.
  const [glyph, statusStyle] =
    part.status === 'completed'
      ? ['✓', styles.toolStatusOk]
      : part.status === 'error'
        ? ['✗', styles.toolStatusError]
        : ['…', styles.toolStatusPending];

  const inputText = part.status === 'pending' || part.status === 'running' ? formatToolInput(part.input) : null;

  // numberOfLines can't tell us whether it actually truncated anything, so
  // this is a rough proxy for "is there plausibly more than the clip shows"
  // — good enough to decide whether the toggle is worth showing at all.
  const showToggle =
    (part.error?.length ?? 0) > 200 ||
    (part.output?.length ?? 0) > 200 ||
    (part.title?.length ?? 0) > 40 ||
    (inputText?.length ?? 0) > 200;

  return (
    <View style={styles.toolBox}>
      <Pressable style={styles.toolHeader} onPress={() => setExpanded(e => !e)}>
        <Text style={[styles.toolStatus, statusStyle]} accessibilityLabel={part.status}>
          {glyph}
        </Text>
        <Text style={styles.toolName} numberOfLines={expanded ? undefined : 1}>
          <Text style={styles.promptMark}>{'$ '}</Text>
          {part.title || part.tool}
        </Text>
        {part.background && (
          <Text style={styles.toolBackgroundTag} accessibilityLabel="Runs in the background">
            background
          </Text>
        )}
      </Pressable>
      {inputText ? (
        <Pressable onPress={() => setExpanded(e => !e)}>
          <Text style={styles.toolInputText} numberOfLines={expanded ? undefined : 4}>
            {inputText}
          </Text>
        </Pressable>
      ) : null}
      {part.status === 'error' && part.error ? (
        <Pressable onPress={() => setExpanded(e => !e)}>
          <Text style={styles.toolError} numberOfLines={expanded ? undefined : 4}>
            {part.error}
          </Text>
        </Pressable>
      ) : null}
      {part.status === 'completed' && part.output ? (
        <Pressable onPress={() => setExpanded(e => !e)}>
          <Text style={styles.toolOutput} numberOfLines={expanded ? undefined : 6}>
            {part.output}
          </Text>
        </Pressable>
      ) : null}
      {showToggle && (
        <Text style={styles.toolToggle} onPress={() => setExpanded(e => !e)}>
          {expanded ? 'Show less' : 'Show more'}
        </Text>
      )}
    </View>
  );
}



function makeStyles(theme: Theme) {
  return StyleSheet.create({
    container: {
      flex: 1,
      backgroundColor: theme.bg,
    },
    center: {
      flex: 1,
      alignItems: 'center',
      justifyContent: 'center',
      backgroundColor: theme.bg,
    },
    error: {
      color: theme.danger,
    },
    menuBackdrop: {
      flex: 1,
      backgroundColor: 'rgba(0,0,0,0.3)',
      alignItems: 'flex-end',
      padding: 12,
    },
    menuCard: {
      minWidth: 180,
      borderRadius: 10,
      backgroundColor: theme.surface,
      borderWidth: 1,
      borderColor: theme.border,
      overflow: 'hidden',
    },
    menuRow: {
      paddingHorizontal: 16,
      paddingVertical: 14,
    },
    menuRowText: {
      fontFamily: SANS,
      fontSize: 15,
      fontWeight: '600',
      color: theme.text,
    },
    menuRowTextDisabled: {
      opacity: 0.5,
    },
    menuRowTextDestructive: {
      color: theme.danger,
    },
    menuDivider: {
      height: 1,
      backgroundColor: theme.border,
    },
    selectBackdrop: {
      flex: 1,
      backgroundColor: 'rgba(0,0,0,0.4)',
      justifyContent: 'center',
      padding: 16,
    },
    selectCard: {
      maxHeight: '80%',
      borderRadius: 10,
      backgroundColor: theme.surface,
      borderWidth: 1,
      borderColor: theme.border,
      overflow: 'hidden',
    },
    selectScroll: {
      padding: 14,
    },
    selectText: {
      fontFamily: SANS,
      fontSize: 16,
      letterSpacing: -0.15,
      lineHeight: 25,
      color: theme.text,
    },
    selectActions: {
      flexDirection: 'row',
      justifyContent: 'flex-end',
      borderTopWidth: 1,
      borderTopColor: theme.border,
    },
    directory: {
      fontFamily: SANS,
      fontSize: 11,
      color: theme.textMuted,
      marginTop: 2,
      paddingHorizontal: 16,
    },
    unreachableHint: {
      fontFamily: SANS,
      fontSize: 12,
      color: theme.danger,
      paddingHorizontal: 16,
      paddingTop: 8,
    },
    chatArea: {
      flex: 1,
    },
    bannerOverlay: {
      position: 'absolute',
      top: 0,
      left: 0,
      right: 0,
      zIndex: 2,
      elevation: 2,
    },
    chatErrorRow: {
      flexDirection: 'row',
      alignItems: 'flex-start',
      justifyContent: 'space-between',
      gap: 8,
      paddingHorizontal: 16,
      paddingTop: 8,
      paddingBottom: 8,
      backgroundColor: theme.dangerBg,
      borderBottomWidth: 1,
      borderBottomColor: theme.danger,
    },
    chatError: {
      fontFamily: SANS,
      flex: 1,
      minWidth: 0,
      color: theme.danger,
      fontSize: 13,
    },
    chatNotice: {
      fontFamily: SANS,
      color: theme.textMuted,
      paddingHorizontal: 16,
      paddingTop: 8,
      paddingBottom: 8,
      backgroundColor: theme.surface,
      fontSize: 13,
      fontStyle: 'italic',
    },
    permissionBox: {
      margin: 16,
      marginBottom: 0,
      padding: 12,
      borderRadius: 8,
      borderWidth: 1,
      borderColor: theme.primary,
      backgroundColor: theme.surfaceAlt,
    },
    permissionTitle: {
      fontFamily: SANS,
      fontSize: 13,
      fontWeight: '700',
      color: theme.text,
    },
    permissionPatterns: {
      fontFamily: SANS,
      fontSize: 12,
      color: theme.textMuted,
      marginTop: 4,
    },
    permissionActions: {
      flexDirection: 'row',
      gap: 8,
      marginTop: 10,
    },
    permissionButton: {
      paddingHorizontal: 12,
      paddingVertical: 6,
      borderRadius: 6,
      backgroundColor: theme.primary,
    },
    permissionDeny: {
      backgroundColor: theme.danger,
    },
    permissionButtonText: {
      fontFamily: SANS,
      color: theme.primaryText,
      fontWeight: '600',
      fontSize: 13,
    },
    questionOptions: {
      gap: 6,
      marginTop: 10,
    },
    questionOption: {
      padding: 10,
      borderRadius: 6,
      borderWidth: 1,
      borderColor: theme.border,
      backgroundColor: theme.surface,
    },
    questionOptionSelected: {
      borderColor: theme.primary,
      backgroundColor: theme.surfaceAlt,
    },
    questionOptionLabel: {
      fontFamily: SANS,
      fontSize: 13,
      fontWeight: '600',
      color: theme.text,
    },
    questionOptionDesc: {
      fontFamily: SANS,
      fontSize: 11,
      color: theme.textMuted,
      marginTop: 2,
    },
    questionCustomInput: {
      fontFamily: SANS,
      marginTop: 8,
      borderWidth: 1,
      borderColor: theme.border,
      borderRadius: 6,
      paddingHorizontal: 10,
      paddingVertical: 8,
      fontSize: 13,
      color: theme.text,
      backgroundColor: theme.surface,
    },
    permissionButtonDisabled: {
      opacity: 0.5,
    },
    chatContainer: {
      flex: 1,
    },
    // Transparent, so the PixelField behind it shows through; the screen's
    // container already paints theme.bg.
    chat: {
      flex: 1,
    },
    jumpToBottomButton: {
      position: 'absolute',
      bottom: 14,
      alignSelf: 'center',
      flexDirection: 'row',
      alignItems: 'center',
      paddingHorizontal: 14,
      paddingVertical: 7,
      borderRadius: 6,
      borderWidth: 1,
      borderColor: theme.border,
      backgroundColor: theme.surface,
      shadowColor: '#000',
      shadowOpacity: 0.2,
      shadowRadius: 4,
      shadowOffset: {width: 0, height: 2},
      elevation: 4,
    },
    jumpToBottomText: {
      fontFamily: SANS,
      color: theme.text,
      fontSize: 12,
      fontWeight: '600',
    },
    olderSpinner: {
      paddingVertical: 8,
    },
    chatContent: {
      padding: 16,
      // The web's list: room below the last turn, since it follows the
      // bottom by scrolling after each size change (a frame behind).
      paddingBottom: 120,
      gap: 16,
    },
    // Inverted (native): paddingTop is the gap above the composer, at the
    // bottom of the screen; paddingBottom the one at the top.
    chatContentInverted: {
      paddingHorizontal: 16,
      paddingTop: 26,
      paddingBottom: 22,
      gap: 16,
    },
    bubble: {
      maxWidth: '85%',
      borderRadius: 6,
      paddingVertical: 7,
      paddingHorizontal: 11,
    },
    // Your messages: an outlined prompt in the theme's accent.
    bubbleYou: {
      alignSelf: 'flex-end',
      backgroundColor: 'transparent',
      borderWidth: 1,
      borderColor: theme.primary,
    },
    promptMark: {
      color: theme.primary,
    },
    // Dashed border (not just opacity) so this reads as "hasn't been sent
    // yet" rather than "older/faded text" — dimming alone looked too close
    // to a normal message that had simply scrolled out of focus.
    bubbleQueued: {
      opacity: 0.7,
      borderWidth: 1,
      borderStyle: 'dashed',
      borderColor: theme.textMuted,
    },
    queuedThumbs: {
      flexDirection: 'row',
      flexWrap: 'wrap',
      gap: 6,
      marginTop: 4,
    },
    queuedThumb: {
      width: 72,
      height: 72,
      borderRadius: 6,
      backgroundColor: theme.surfaceAlt,
    },
    queueList: {
      gap: 4,
      marginTop: 10,
    },
    queuedItem: {
      alignItems: 'flex-end',
      gap: 2,
    },
    queuedBadge: {
      paddingHorizontal: 8,
      paddingVertical: 2,
      borderRadius: 10,
      backgroundColor: theme.surfaceAlt,
    },
    queuedBadgeText: {
      fontFamily: SANS,
      fontSize: 10,
      fontWeight: '700',
      textTransform: 'uppercase',
      color: theme.textMuted,
    },
    queueBanner: {
      fontFamily: SANS,
      fontSize: 12,
      color: theme.textMuted,
      paddingHorizontal: 16,
      paddingTop: 8,
      fontStyle: 'italic',
    },
    // Under the user's image, on their side.
    decodedNote: {
      alignSelf: 'flex-end',
      maxWidth: '85%',
    },
    decodedText: {
      fontFamily: SANS,
      fontSize: 13,
      lineHeight: 19,
      color: theme.textMuted,
    },
    // Notices and other agent-side items: no bubble either.
    bubbleAssistant: {
      alignSelf: 'flex-start',
      maxWidth: '100%',
      paddingHorizontal: 0,
      backgroundColor: 'transparent',
      gap: 6,
    },
    // The agent's reply, straight on the background.
    agentTurn: {
      alignSelf: 'stretch',
      gap: 10,
    },
    agentLabel: {
      fontFamily: SANS,
      fontSize: 13,
      fontWeight: '600',
      color: theme.primary,
    },
    youText: {
      fontFamily: SANS,
      fontSize: 16,
      letterSpacing: -0.15,
      lineHeight: 25,
      color: theme.text,
    },
    assistantText: {
      fontFamily: SANS,
      fontSize: 16,
      letterSpacing: -0.15,
      lineHeight: 25,
      color: theme.text,
    },
    cursor: {
      color: theme.primary,
    },
    boldText: {
      fontWeight: '700',
    },
    italicText: {
      fontStyle: 'italic',
    },
    linkText: {
      color: theme.primary,
      textDecorationLine: 'underline',
    },
    heading: {
      marginTop: 6,
      marginBottom: 2,
      color: theme.primary,
    },
    // Indent (paddingLeft) is set per item from its nesting depth.
    listItemRow: {
      flexDirection: 'row',
      gap: 6,
    },
    listItemText: {
      flex: 1,
      minWidth: 0,
    },
    // A fixed-width gutter, so item text lines up under itself and wrapped
    // lines hang clear of the marker.
    listBullet: {
      width: 14,
      textAlign: 'center',
      color: theme.textMuted,
    },
    // Numbers right-aligned in a wider gutter, so "9." and "10." line up.
    listNumber: {
      width: 24,
      textAlign: 'right',
      fontVariant: ['tabular-nums'],
    },
    inlineCode: {
      fontFamily: MONO,
      backgroundColor: theme.inlineCodeBg,
      color: theme.primary,
      fontSize: 14,
      letterSpacing: 0,
    },
    codeBlock: {
      backgroundColor: theme.codeBg,
      borderWidth: 1,
      borderColor: theme.codeBorder,
      borderRadius: 6,
      padding: 8,
    },
    codeBlockHeader: {
      flexDirection: 'row',
      alignItems: 'center',
      justifyContent: 'space-between',
      marginBottom: 4,
    },
    codeLang: {
      fontFamily: MONO,
      fontSize: 11,
      fontWeight: '700',
      color: theme.textMuted,
      textTransform: 'uppercase',
    },
    codeLangSpacer: {
      flex: 1,
    },
    codeCopyButton: {
      padding: 4,
    },
    codeCopiedText: {
      fontFamily: SANS,
      fontSize: 11,
      fontWeight: '600',
      color: theme.textMuted,
    },
    codeText: {
      fontFamily: MONO,
      fontSize: 13,
      lineHeight: CODE_LINE_HEIGHT,
      color: theme.codeText,
    },
    // A hard height cap via maxHeight on the wrapping View (not
    // numberOfLines on the Text) — numberOfLines doesn't reliably clip a
    // Text inside a horizontal ScrollView (the ScrollView gives it
    // unconstrained width, and Android in particular can then ignore the
    // line clamp). "Show more" switches to codeScrollExpanded, a *larger*
    // fixed cap with its own vertical scroll — never fully unbounded, so an
    // enormous block (a huge table, a long log dump) can't grow to dominate
    // the whole chat even when expanded; you scroll within the block itself.
    codeScrollClamped: {
      maxHeight: CODE_LINE_HEIGHT * CODE_BLOCK_COLLAPSED_LINES,
      overflow: 'hidden',
    },
    codeScrollExpanded: {
      maxHeight: CODE_LINE_HEIGHT * 40,
      overflow: 'hidden',
    },
    tableScroll: {
      flexGrow: 0,
      marginVertical: 2,
    },
    table: {
      borderWidth: 1,
      borderColor: theme.codeBorder,
      borderRadius: 6,
      overflow: 'hidden',
    },
    tableRow: {
      flexDirection: 'row',
      borderBottomWidth: StyleSheet.hairlineWidth,
      borderBottomColor: theme.codeBorder,
    },
    tableRowLast: {
      borderBottomWidth: 0,
    },
    tableHeaderRow: {
      backgroundColor: theme.codeBg,
      borderBottomWidth: 1,
    },
    tableCell: {
      paddingHorizontal: 8,
      paddingVertical: 5,
      borderRightWidth: StyleSheet.hairlineWidth,
      borderRightColor: theme.codeBorder,
      justifyContent: 'center',
    },
    tableCellLast: {
      borderRightWidth: 0,
    },
    tableText: {
      fontFamily: SANS,
      fontSize: 14,
      lineHeight: 20,
      color: theme.text,
    },
    reasoningBox: {
      borderLeftWidth: 2,
      borderLeftColor: theme.border,
      paddingLeft: 10,
    },
    reasoningLabel: {
      fontFamily: SANS,
      fontSize: 12,
      color: theme.textMuted,
      marginBottom: 2,
    },
    reasoningText: {
      fontFamily: SANS,
      fontSize: 14,
      lineHeight: 21,
      color: theme.textMuted,
    },
    chip: {
      fontFamily: SANS,
      fontSize: 12,
      color: theme.textMuted,
      backgroundColor: theme.surfaceAlt,
      alignSelf: 'flex-start',
      paddingHorizontal: 8,
      paddingVertical: 2,
      borderRadius: 10,
    },
    notice: {
      fontFamily: SANS,
      fontSize: 12,
      color: theme.textMuted,
      fontStyle: 'italic',
    },
    // A tool call reads like a terminal line ("✓ $ bash ls -la"), its input
    // and output indented under a rule.
    toolBox: {
      paddingVertical: 2,
      minWidth: 0,
      alignSelf: 'stretch',
    },
    toolStatus: {
      fontFamily: SANS,
      fontSize: 12,
      width: 14,
      textAlign: 'center',
    },
    toolStatusOk: {
      color: theme.success,
    },
    toolStatusError: {
      color: theme.danger,
    },
    toolStatusPending: {
      color: theme.textMuted,
    },
    toolHeader: {
      flexDirection: 'row',
      alignItems: 'center',
      gap: 6,
      minWidth: 0,
    },
    // On a tool call that runs as a background job (see BackgroundJobs).
    toolBackgroundTag: {
      fontFamily: SANS,
      fontSize: 10,
      fontWeight: '700',
      textTransform: 'uppercase',
      color: theme.textMuted,
      backgroundColor: theme.surfaceAlt,
      paddingHorizontal: 6,
      paddingVertical: 1,
      borderRadius: 4,
      overflow: 'hidden',
    },
    toolName: {
      fontFamily: MONO,
      flex: 1,
      minWidth: 0,
      fontSize: 13,
      fontWeight: '600',
      color: theme.text,
    },
    toolOutput: {
      fontFamily: MONO,
      borderLeftWidth: 1,
      borderLeftColor: theme.border,
      paddingLeft: 8,
      marginLeft: 6,
      fontSize: 12,
      lineHeight: 18,
      color: theme.textMuted,
      marginTop: 4,
      flexShrink: 1,
      minWidth: 0,
      // wordBreak is a react-native-web-only CSS property; RN itself wraps
      // on whitespace only, which does nothing for an unbroken long token
      // (a path/URL) — this is what actually forces those to wrap.
      // @ts-expect-error not in RN's ViewStyle type
      wordBreak: 'break-all',
    },
    toolError: {
      fontFamily: MONO,
      borderLeftWidth: 1,
      borderLeftColor: theme.danger,
      paddingLeft: 8,
      marginLeft: 6,
      fontSize: 12,
      lineHeight: 18,
      color: theme.danger,
      marginTop: 4,
      flexShrink: 1,
      minWidth: 0,
      wordBreak: 'break-all',
    },
    // Distinct from toolOutput (the result) — this is the request, shown
    // while pending/running so there's something to look at besides the bare
    // tool name (e.g. the actual bash command about to run).
    toolInputText: {
      fontFamily: MONO,
      borderLeftWidth: 1,
      borderLeftColor: theme.border,
      paddingLeft: 8,
      marginLeft: 6,
      fontSize: 12,
      lineHeight: 18,
      color: theme.text,
      marginTop: 4,
      flexShrink: 1,
      minWidth: 0,
      wordBreak: 'break-all',
    },
    toolToggle: {
      fontFamily: SANS,
      fontSize: 12,
      fontWeight: '600',
      color: theme.primary,
      marginTop: 6,
    },
    composer: {
      padding: 12,
      gap: 8,
      borderTopWidth: 1,
      borderTopColor: theme.border,
      backgroundColor: theme.bg,
    },
    // The buttons stay at the bottom, at single-line height, as the input
    // grows.
    composerRow: {
      flexDirection: 'row',
      alignItems: 'flex-end',
      gap: 8,
    },
    composerInput: {
      fontFamily: SANS,
      flex: 1,
      borderWidth: 1,
      borderColor: theme.border,
      borderRadius: 6,
      paddingHorizontal: 10,
      paddingVertical: COMPOSER_PAD_V,
      fontSize: 16,
      letterSpacing: -0.15,
      lineHeight: COMPOSER_LINE_HEIGHT,
      textAlignVertical: 'top',
      color: theme.text,
      backgroundColor: theme.surface,
    },
    attachButton: {
      height: COMPOSER_MIN_HEIGHT,
      borderWidth: 1,
      borderColor: theme.border,
      borderRadius: 6,
      paddingHorizontal: 10,
      alignItems: 'center',
      justifyContent: 'center',
      backgroundColor: theme.surface,
    },
    attachButtonDisabled: {
      opacity: 0.4,
    },
    attachRow: {
      flexGrow: 0,
    },
    attachRowContent: {
      gap: 8,
    },
    attachThumb: {
      width: 56,
      height: 56,
      borderRadius: 6,
      borderWidth: 1,
      borderColor: theme.border,
      overflow: 'hidden',
      backgroundColor: theme.surfaceAlt,
    },
    attachThumbImage: {
      width: '100%',
      height: '100%',
    },
    attachRemove: {
      position: 'absolute',
      top: 2,
      right: 2,
      width: 18,
      height: 18,
      borderRadius: 9,
      backgroundColor: 'rgba(0,0,0,0.6)',
      alignItems: 'center',
      justifyContent: 'center',
    },
    sendButton: {
      height: COMPOSER_MIN_HEIGHT,
      backgroundColor: theme.primary,
      borderRadius: 6,
      paddingHorizontal: 16,
      justifyContent: 'center',
    },
    sendButtonText: {
      fontFamily: SANS,
      color: theme.primaryText,
      fontWeight: '600',
    },
    stopButton: {
      height: COMPOSER_MIN_HEIGHT,
      backgroundColor: theme.danger,
      borderRadius: 6,
      paddingHorizontal: 16,
      alignItems: 'center',
      justifyContent: 'center',
    },
    // Kept mounted (not conditionally rendered) so toggling chat.busy never
    // reflows the composer row — see its usage site's comment.
    stopButtonHidden: {
      opacity: 0,
    },
  });
}
