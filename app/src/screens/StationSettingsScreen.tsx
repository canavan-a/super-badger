import React, {useCallback, useEffect, useRef, useState} from 'react';
import {
  ActivityIndicator,
  Animated,
  PanResponder,
  Pressable,
  ScrollView,
  StyleSheet,
  Switch,
  Text,
  TextInput,
  View,
} from 'react-native';

import type {HeaderInfo} from '../App';
import {
  formatDataPointValue,
  getStation,
  getStationDataPoints,
  hideStationDataPoint,
  ImageDecoder,
  listDecoders,
  listProviders,
  modelAcceptsImages,
  reorderStationDataPoints,
  Station,
  StationDataPoint,
  TopBarActionKey,
  updateStation,
  updateStationDataPointSettings,
} from '../api';
import {DataPointChart} from '../components/DataPointChart';
import {Icon} from '../components/Icon';
import {ModelLimitSettings} from '../components/ModelLimitSettings';
import {moveItem} from '../components/StationLayoutSettings';
import {platformConfirm} from '../platformConfirm';
import {Route} from '../routes';
import {STATION_COLORS} from '../stationColors';
import {Theme, useTheme} from '../theme';

// Per-station settings tab for the Super Galleon Station Standard API: shows
// every ad hoc data point the server has polled for this station (see
// server/metrics), how recently it updated, a toggle to surface it on the
// station's top bar, and an optional above/below threshold that triggers a
// push notification when crossed (server/api/ws.go's datapoint_threshold).
export function StationSettingsScreen({
  stationId,
  onHeaderChange,
  onNavigate,
}: {
  stationId: number;
  onHeaderChange: (info: HeaderInfo | null) => void;
  onNavigate: (route: Route) => void;
}): React.JSX.Element {
  const theme = useTheme();
  const styles = makeStyles(theme);

  const [station, setStation] = useState<Station | null>(null);
  const [points, setPoints] = useState<StationDataPoint[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [expandedKey, setExpandedKey] = useState<string | null>(null);
  const [nameDraft, setNameDraft] = useState('');
  const [aliasDraft, setAliasDraft] = useState('');
  const [continueDraft, setContinueDraft] = useState('');
  // Top bar list drag: the held point's key and how far it's been dragged.
  // Mirrored into refs for the PanResponder callbacks (see TopBarRow).
  const [topBarDrag, setTopBarDrag] = useState<{key: string; dy: number} | null>(null);
  const topBarDragRef = useRef(topBarDrag);
  topBarDragRef.current = topBarDrag;
  const pointsRef = useRef(points);
  pointsRef.current = points;

  // The poll mustn't clobber local edits. Every local write bumps a
  // generation counter and holds a pending count while in flight; a poll
  // result is dropped if a write was in flight when the poll started, started
  // after it, or is still running — in each case the server may have read the
  // row before the write landed. Points whose
  // settings have been edited but not saved yet (typing a label) keep their
  // local settings and only take the fresh value from the poll.
  const stationWrites = useRef({gen: 0, pending: 0});
  const pointWrites = useRef({gen: 0, pending: 0});
  const dirtyPoints = useRef(new Set<string>());

  const refresh = useCallback(() => {
    const stationGen = stationWrites.current.pending === 0 ? stationWrites.current.gen : -1;
    const pointGen = pointWrites.current.pending === 0 ? pointWrites.current.gen : -1;
    Promise.all([getStation(stationId), getStationDataPoints(stationId)])
      .then(([st, pts]) => {
        if (stationWrites.current.gen === stationGen && stationWrites.current.pending === 0) {
          setStation(st);
        }
        if (pointWrites.current.gen === pointGen && pointWrites.current.pending === 0) {
          setPoints(prev => mergePolledPoints(pts, prev, dirtyPoints.current));
        }
      })
      .catch(err => setError(String(err)))
      .finally(() => setLoading(false));
  }, [stationId]);

  // Runs a station PATCH with the guards above, applying `optimistic` right
  // away. Only the last of overlapping writes applies the server's reply, so
  // a slow earlier response can't undo a later toggle.
  const writeStation = async (updates: Parameters<typeof updateStation>[1], optimistic?: Partial<Station>) => {
    const w = stationWrites.current;
    w.gen++;
    w.pending++;
    const gen = w.gen;
    if (optimistic) {
      setStation(prev => (prev ? {...prev, ...optimistic} : prev));
    }
    try {
      const updated = await updateStation(stationId, updates);
      if (w.gen === gen) {
        setStation(updated);
      }
    } catch (err) {
      setError(String(err));
    } finally {
      w.pending--;
    }
  };

  // Same guard for data point writes (settings, reorder, hide).
  const trackPointWrite = async (write: Promise<unknown>) => {
    const w = pointWrites.current;
    w.gen++;
    w.pending++;
    try {
      await write;
    } finally {
      w.pending--;
    }
  };

  useEffect(() => {
    refresh();
    const interval = setInterval(refresh, 10000);
    return () => clearInterval(interval);
  }, [refresh]);

  useEffect(() => {
    onHeaderChange({
      title: station ? `${station.name} · Data Points` : 'Data Points',
      // Replaces the "⚙" used to get here from the chat screen with a way
      // back to it, rather than leaving the owner stuck on this tab.
      actions: [
        {label: 'Chat', icon: 'chevron-left', onPress: () => onNavigate({name: 'stationDetail', id: stationId})},
      ],
    });
    return () => onHeaderChange(null);
  }, [station, stationId, onHeaderChange, onNavigate]);

  useEffect(() => {
    setNameDraft(station?.name ?? '');
  }, [station?.name]);

  // The title shown on the home list and the chat screen's top bar. Blank or
  // unchanged: put the current name back rather than saving it.
  const saveName = () => {
    const name = nameDraft.trim();
    if (!station || !name || name === station.name) {
      setNameDraft(station?.name ?? '');
      return;
    }
    writeStation({name}, {name});
  };

  useEffect(() => {
    setAliasDraft(station?.alias ?? '');
  }, [station?.alias]);

  const saveAlias = () => writeStation({alias: aliasDraft.trim() || null});

  useEffect(() => {
    setContinueDraft(station?.auto_continue_prompt ?? '');
  }, [station?.auto_continue_prompt]);

  const toggleAutoMode = (enabled: boolean) => writeStation({auto_mode: enabled}, {auto_mode: enabled});

  // Which image decode model this station sends images through when its
  // own model can't see them (null: the default).
  const [decoders, setDecoders] = useState<ImageDecoder[]>([]);
  const [seesImages, setSeesImages] = useState(false);
  const providerId = station?.provider_id;
  const modelId = station?.model_id;
  useEffect(() => {
    listDecoders()
      .then(res => setDecoders(res.decoders))
      .catch(() => setDecoders([]));
  }, []);
  useEffect(() => {
    if (!providerId || !modelId) return;
    listProviders()
      .then(res => setSeesImages(modelAcceptsImages(res, providerId, modelId)))
      .catch(() => setSeesImages(false));
  }, [providerId, modelId]);
  const bindDecoder = (id: number | null) =>
    writeStation({image_decoder_id: id ?? 0}, {image_decoder_id: id});
  const defaultDecoder = decoders.find(d => d.is_default);

  const saveContinuePrompt = () => writeStation({auto_continue_prompt: continueDraft.trim()});

  const saveColor = (color: string) => writeStation({color}, {color});

  const toggleTopBarAction = (key: TopBarActionKey, enabled: boolean) => {
    if (!station) return;
    const next = enabled
      ? [...station.top_bar_actions, key]
      : station.top_bar_actions.filter(a => a !== key);
    writeStation({top_bar_actions: next}, {top_bar_actions: next});
  };

  const hide = (key: string) => {
    const point = points.find(p => p.key === key);
    platformConfirm(
      'Hide data point',
      `Hide "${point?.label || key}" until fresh data arrives for it?`,
      'Hide',
      async () => {
        setPoints(prev => prev.filter(p => p.key !== key));
        try {
          await trackPointWrite(hideStationDataPoint(stationId, key));
        } catch (err) {
          setError(String(err));
        }
      },
    );
  };

  const reorder = async (from: number, to: number) => {
    if (from === to) return;
    setPoints(prev => {
      const next = prev.slice();
      const [moved] = next.splice(from, 1);
      next.splice(to, 0, moved);
      trackPointWrite(reorderStationDataPoints(stationId, next.map(p => p.key))).catch(err => setError(String(err)));
      return next;
    });
  };

  // Reorders only the top bar points among themselves: they keep the slots
  // they already occupy in the full list, so points that aren't on the top
  // bar don't move.
  const reorderTopBar = (from: number, to: number) => {
    const current = pointsRef.current;
    const slots = current.flatMap((p, i) => (p.show_on_top_bar ? [i] : []));
    const reordered = moveItem(
      slots.map(i => current[i]),
      from,
      to,
    );
    const next = current.slice();
    slots.forEach((slot, i) => {
      next[slot] = reordered[i];
    });
    setPoints(next);
    trackPointWrite(reorderStationDataPoints(stationId, next.map(p => p.key))).catch(err => {
      setError(`Couldn't save: ${String(err)}`);
      setPoints(current);
    });
  };

  const topBarTarget = (from: number, dy: number, count: number) =>
    Math.max(0, Math.min(count - 1, from + Math.round(dy / TOP_BAR_ROW_HEIGHT)));

  const endTopBarDrag = () => {
    const d = topBarDragRef.current;
    setTopBarDrag(null);
    if (!d) {
      return;
    }
    const list = pointsRef.current.filter(p => p.show_on_top_bar);
    const from = list.findIndex(p => p.key === d.key);
    if (from < 0) {
      return;
    }
    const to = topBarTarget(from, d.dy, list.length);
    if (to !== from) {
      reorderTopBar(from, to);
    }
  };

  // Merges `updates` into the point and saves it in one step (rather than a
  // separate patch-then-save) so a rapid patch immediately followed by a
  // save (e.g. tapping the decimals stepper) always persists the value just
  // set, not whatever was in `points` before React re-renders.
  const patch = (key: string, updates: Partial<StationDataPoint>) => {
    dirtyPoints.current.add(key);
    setPoints(prev => prev.map(p => (p.key === key ? {...p, ...updates} : p)));
  };

  const patchAndSave = (key: string, updates: Partial<StationDataPoint>) => {
    setPoints(prev =>
      prev.map(p => {
        if (p.key !== key) return p;
        const next = {...p, ...updates};
        save(next);
        return next;
      }),
    );
  };

  const save = async (point: StationDataPoint) => {
    // Cleared now rather than on success: an edit made while this is in
    // flight marks it dirty again, and the write guard covers the gap.
    dirtyPoints.current.delete(point.key);
    try {
      await trackPointWrite(
        updateStationDataPointSettings(stationId, point.key, {
          label: point.label,
          decimals: point.decimals,
          show_on_top_bar: point.show_on_top_bar,
          threshold_enabled: point.threshold_enabled,
          threshold_value: point.threshold_value,
          threshold_direction: point.threshold_direction,
        }),
      );
    } catch (err) {
      setError(String(err));
    }
  };

  if (loading) {
    return (
      <View style={styles.center}>
        <ActivityIndicator color={theme.text} />
      </View>
    );
  }

  const topBarPoints = points.filter(p => p.show_on_top_bar);
  const dragFrom = topBarDrag ? topBarPoints.findIndex(p => p.key === topBarDrag.key) : -1;
  const dragTarget = topBarDrag && dragFrom >= 0 ? topBarTarget(dragFrom, topBarDrag.dy, topBarPoints.length) : -1;
  // Rows between the held one and its drop slot slide over to open a gap,
  // previewing the drop (same as StationLayoutSettings).
  const topBarShift = (index: number) => {
    if (dragFrom < 0 || index === dragFrom) {
      return 0;
    }
    if (dragFrom < dragTarget && index > dragFrom && index <= dragTarget) {
      return -TOP_BAR_ROW_HEIGHT;
    }
    if (dragFrom > dragTarget && index >= dragTarget && index < dragFrom) {
      return TOP_BAR_ROW_HEIGHT;
    }
    return 0;
  };

  return (
    <ScrollView
      style={styles.scroll}
      contentContainerStyle={styles.container}
      scrollEnabled={topBarDrag === null}>
      {error && <Text style={styles.error}>{error}</Text>}

      <View style={styles.card}>
        <Text style={styles.label}>Station identity</Text>

        <View style={styles.rowBetween}>
          <Text style={styles.subLabel}>Name</Text>
          <View style={styles.aliasInputRow}>
            <TextInput
              style={styles.labelInput}
              value={nameDraft}
              onChangeText={setNameDraft}
              onBlur={saveName}
              placeholder="station name"
              placeholderTextColor={theme.textMuted}
            />
            <Pressable style={styles.saveButton} onPress={saveName}>
              <Text style={styles.saveButtonText}>Save</Text>
            </Pressable>
          </View>
        </View>
        <Text style={styles.hint}>
          The title on the home list and at the top of the chat. Metrics keep finding the station by its tag.
        </Text>

        <View style={styles.rowBetween}>
          <Text style={styles.subLabel}>Alias / tag</Text>
          <View style={styles.aliasInputRow}>
            <TextInput
              style={styles.labelInput}
              value={aliasDraft}
              onChangeText={setAliasDraft}
              onBlur={saveAlias}
              placeholder="none"
              placeholderTextColor={theme.textMuted}
              autoCapitalize="none"
            />
            <Pressable style={styles.saveButton} onPress={saveAlias}>
              <Text style={styles.saveButtonText}>Save</Text>
            </Pressable>
          </View>
        </View>
        <Text style={styles.hint}>
          Metric sources can target this station by this tag instead of its ID or exact name.
        </Text>

        <View style={styles.rowBetween}>
          <Text style={styles.subLabel}>Color</Text>
          <View style={styles.colorRow}>
            {STATION_COLORS.map(color => (
              <Pressable
                key={color}
                style={[styles.colorSwatch, {backgroundColor: color}]}
                onPress={() => saveColor(color)}>
                {station?.color === color ? <Icon name="check" size={13} color="#fff" strokeWidth={3} /> : null}
              </Pressable>
            ))}
          </View>
        </View>
      </View>

      <View style={styles.card}>
        <View style={styles.rowBetween}>
          <Text style={styles.label}>Auto mode</Text>
          <Switch value={station?.auto_mode ?? false} onValueChange={toggleAutoMode} />
        </View>
        <Text style={styles.hint}>
          When a reply runs out of context, the server compacts the conversation and sends the continue
          prompt below instead of stopping on the error. You'll get a notification while it compacts.
        </Text>

        {station?.auto_mode ? (
          <>
            <Text style={styles.subLabel}>Continue prompt</Text>
            <TextInput
              style={styles.promptInput}
              value={continueDraft}
              onChangeText={setContinueDraft}
              onBlur={saveContinuePrompt}
              placeholder="Continue where you left off."
              placeholderTextColor={theme.textMuted}
              multiline
            />
            <View style={styles.promptActions}>
              <Text style={styles.hint}>Empty uses the default shown.</Text>
              <Pressable style={styles.saveButton} onPress={saveContinuePrompt}>
                <Text style={styles.saveButtonText}>Save</Text>
              </Pressable>
            </View>
          </>
        ) : null}
      </View>

      <View style={styles.card}>
        <Text style={styles.label}>Image decode model</Text>
        <Text style={styles.hint}>
          {seesImages
            ? "This station's model takes images itself, so images go straight to it. The choice below only applies if its model changes."
            : "This station's model can't see images. Images you attach are described by this model first, and the description is sent on as text."}
        </Text>
        {decoders.length === 0 ? (
          <Text style={styles.hint}>None yet: add one with + → New image decode model.</Text>
        ) : (
          <View style={styles.decoderChips}>
            <Pressable
              style={[styles.decoderChip, station?.image_decoder_id == null && styles.decoderChipSelected]}
              onPress={() => bindDecoder(null)}>
              <Text
                style={[styles.decoderChipText, station?.image_decoder_id == null && styles.decoderChipTextSelected]}>
                Default{defaultDecoder ? ` (${defaultDecoder.name})` : ''}
              </Text>
            </Pressable>
            {decoders.map(d => (
              <Pressable
                key={d.id}
                style={[styles.decoderChip, station?.image_decoder_id === d.id && styles.decoderChipSelected]}
                onPress={() => bindDecoder(d.id)}>
                <Text
                  style={[styles.decoderChipText, station?.image_decoder_id === d.id && styles.decoderChipTextSelected]}>
                  {d.name}
                </Text>
              </Pressable>
            ))}
          </View>
        )}
      </View>

      {station ? (
        <View style={styles.card}>
          <Text style={styles.label}>Model context limit</Text>
          <ModelLimitSettings providerId={station.provider_id} modelId={station.model_id} />
        </View>
      ) : null}

      <View style={styles.card}>
        <Text style={styles.label}>Top bar</Text>
        {topBarPoints.length === 0 ? (
          <Text style={styles.hint}>Nothing shown on the top bar yet.</Text>
        ) : (
          <View style={styles.topBarList}>
            {topBarPoints.map((p, index) => (
              <TopBarRow
                key={p.key}
                point={p}
                dragging={index === dragFrom}
                translateY={index === dragFrom ? topBarDrag!.dy : topBarShift(index)}
                onStart={() => setTopBarDrag({key: p.key, dy: 0})}
                onMove={dy => setTopBarDrag(d => (d ? {...d, dy} : d))}
                onEnd={endTopBarDrag}
                onRemove={() => patchAndSave(p.key, {show_on_top_bar: false})}
                styles={styles}
                theme={theme}
              />
            ))}
          </View>
        )}
        <Text style={styles.hint}>Drag by the handle to reorder, or tap ✕ to remove from the top bar.</Text>

        <View style={styles.divider} />

        <Text style={styles.subLabel}>Badges</Text>
        {TOP_BAR_BADGE_OPTIONS.map(opt => (
          <View key={opt.key} style={styles.rowBetween}>
            <Text style={styles.subLabel}>{opt.label}</Text>
            <Switch
              value={station?.top_bar_actions.includes(opt.key) ?? false}
              onValueChange={v => toggleTopBarAction(opt.key, v)}
            />
          </View>
        ))}

        <View style={styles.divider} />

        <Text style={styles.subLabel}>Actions</Text>
        {TOP_BAR_ACTION_OPTIONS.map(opt => (
          <View key={opt.key} style={styles.rowBetween}>
            <Text style={styles.subLabel}>{opt.label}</Text>
            <Switch
              value={station?.top_bar_actions.includes(opt.key) ?? false}
              onValueChange={v => toggleTopBarAction(opt.key, v)}
            />
          </View>
        ))}
      </View>

      {points.length === 0 ? (
        <Text style={styles.hint}>
          No data points reported for this station yet — configure a metric source in Settings that
          covers it.
        </Text>
      ) : (
        points.map((point, index) => (
          <PointCard
            key={point.key}
            point={point}
            index={index}
            count={points.length}
            expanded={expandedKey === point.key}
            onToggleExpand={() => setExpandedKey(k => (k === point.key ? null : point.key))}
            onHide={() => hide(point.key)}
            onMove={to => reorder(index, to)}
            onPatch={updates => patch(point.key, updates)}
            onPatchAndSave={updates => patchAndSave(point.key, updates)}
            onSave={() => {
              const p = points.find(pp => pp.key === point.key);
              if (p) save(p);
            }}
            stationId={stationId}
            styles={styles}
            theme={theme}
          />
        ))
      )}
    </ScrollView>
  );
}

// Takes a poll's points, but for points with unsaved local edits keeps the
// local settings so typing isn't reset mid-edit; their value and recency
// still come from the poll.
function mergePolledPoints(
  polled: StationDataPoint[],
  local: StationDataPoint[],
  dirty: Set<string>,
): StationDataPoint[] {
  if (dirty.size === 0) {
    return polled;
  }
  const byKey = new Map(local.map(p => [p.key, p]));
  return polled.map(p => {
    const mine = byKey.get(p.key);
    if (!mine || !dirty.has(p.key)) {
      return p;
    }
    return {
      ...p,
      label: mine.label,
      decimals: mine.decimals,
      show_on_top_bar: mine.show_on_top_bar,
      threshold_enabled: mine.threshold_enabled,
      threshold_value: mine.threshold_value,
      threshold_direction: mine.threshold_direction,
    };
  });
}

const ROW_HEIGHT_ESTIMATE = 90;

// Every top bar row is this tall (margin included), so a drag's distance maps
// straight to a target slot without measuring rows.
const TOP_BAR_ROW_HEIGHT = 44;

function TopBarRow({
  point,
  dragging,
  translateY,
  onStart,
  onMove,
  onEnd,
  onRemove,
  styles,
  theme,
}: {
  point: StationDataPoint;
  dragging: boolean;
  translateY: number;
  onStart: () => void;
  onMove: (dy: number) => void;
  onEnd: () => void;
  onRemove: () => void;
  styles: ReturnType<typeof makeStyles>;
  theme: Theme;
}): React.JSX.Element {
  // The responder is created once, so it calls through a ref to always reach
  // the latest callbacks rather than the ones from the first render.
  const handlers = useRef({onStart, onMove, onEnd});
  handlers.current = {onStart, onMove, onEnd};

  const panResponder = useRef(
    PanResponder.create({
      onStartShouldSetPanResponder: () => true,
      onMoveShouldSetPanResponder: () => true,
      onPanResponderGrant: () => handlers.current.onStart(),
      onPanResponderMove: (_evt, gesture) => handlers.current.onMove(gesture.dy),
      onPanResponderRelease: () => handlers.current.onEnd(),
      onPanResponderTerminate: () => handlers.current.onEnd(),
      onPanResponderTerminationRequest: () => false,
    }),
  ).current;

  return (
    <View style={[styles.topBarRow, {transform: [{translateY}]}, dragging && styles.topBarRowDragging]}>
      <View
        {...panResponder.panHandlers}
        style={styles.topBarHandle}
        accessibilityLabel={`Drag ${point.label || point.key}`}>
        <Icon name="drag-handle" size={16} color={theme.textMuted} />
      </View>
      <Text style={styles.topBarRowLabel} numberOfLines={1}>
        {point.label || point.key}
      </Text>
      <Text style={styles.topBarRowValue}>{formatDataPointValue(point.value, point.decimals)}</Text>
      <Pressable style={styles.topBarRemove} onPress={onRemove} accessibilityLabel="Remove from top bar">
        <Icon name="close" size={13} color={theme.textMuted} strokeWidth={2.5} />
      </Pressable>
    </View>
  );
}

function PointCard({
  point,
  index,
  count,
  expanded,
  onToggleExpand,
  onHide,
  onMove,
  onPatch,
  onPatchAndSave,
  onSave,
  stationId,
  styles,
  theme,
}: {
  point: StationDataPoint;
  index: number;
  count: number;
  expanded: boolean;
  onToggleExpand: () => void;
  onHide: () => void;
  onMove: (to: number) => void;
  onPatch: (updates: Partial<StationDataPoint>) => void;
  onPatchAndSave: (updates: Partial<StationDataPoint>) => void;
  onSave: () => void;
  stationId: number;
  styles: ReturnType<typeof makeStyles>;
  theme: Theme;
}): React.JSX.Element {
  const translateY = useRef(new Animated.Value(0)).current;
  const dragging = useRef(false);

  const panResponder = useRef(
    PanResponder.create({
      onStartShouldSetPanResponder: () => true,
      onMoveShouldSetPanResponder: (_evt, gesture) => Math.abs(gesture.dy) > 4,
      onPanResponderGrant: () => {
        dragging.current = true;
      },
      onPanResponderMove: Animated.event([null, {dy: translateY}], {useNativeDriver: false}),
      onPanResponderRelease: (_evt, gesture) => {
        dragging.current = false;
        const offset = Math.round(gesture.dy / ROW_HEIGHT_ESTIMATE);
        const target = Math.max(0, Math.min(count - 1, index + offset));
        Animated.timing(translateY, {toValue: 0, duration: 120, useNativeDriver: false}).start();
        onMove(target);
      },
    }),
  ).current;

  return (
    <Animated.View style={[styles.card, {transform: [{translateY}], zIndex: dragging.current ? 1 : 0}]}>
      <View style={styles.rowBetween}>
        <View {...panResponder.panHandlers} style={styles.dragHandle}>
          <Icon name="drag-handle" size={16} color={theme.textMuted} />
        </View>
        <Pressable style={styles.rowBetweenText} onPress={onToggleExpand}>
          <Text style={styles.label}>{point.label || point.key}</Text>
          {point.label ? <Text style={styles.hint}>{point.key}</Text> : null}
          <Text style={styles.hint}>
            {formatDataPointValue(point.value, point.decimals)} · updated {formatRecency(point.updated_at)}
          </Text>
        </Pressable>
        <Pressable style={styles.trashButton} onPress={onHide} accessibilityLabel="Hide until new data">
          <Icon name="trash" size={17} color={theme.textMuted} />
        </Pressable>
        <Pressable style={styles.expandButton} onPress={onToggleExpand}>
          <Icon name={expanded ? 'chevron-down' : 'chevron-right'} size={16} color={theme.text} />
        </Pressable>
      </View>

      {expanded && <DataPointChart stationId={stationId} dataKey={point.key} decimals={point.decimals} />}

      <View style={styles.rowBetween}>
        <Text style={styles.subLabel}>Label</Text>
        <TextInput
          style={styles.labelInput}
          value={point.label}
          onChangeText={text => onPatch({label: text})}
          onBlur={onSave}
          placeholder={point.key}
          placeholderTextColor={theme.textMuted}
        />
      </View>

      <View style={styles.rowBetween}>
        <Text style={styles.subLabel}>Decimals</Text>
        <View style={styles.decimalsStepper}>
          <Pressable
            style={[styles.decimalsButton, point.decimals <= 0 && styles.decimalsButtonDisabled]}
            onPress={() => onPatchAndSave({decimals: Math.max(0, point.decimals - 1)})}
            disabled={point.decimals <= 0}>
            <Text style={styles.decimalsButtonText}>−</Text>
          </Pressable>
          <Text style={styles.decimalsValue}>{point.decimals}</Text>
          <Pressable
            style={[styles.decimalsButton, point.decimals >= 6 && styles.decimalsButtonDisabled]}
            onPress={() => onPatchAndSave({decimals: Math.min(6, point.decimals + 1)})}
            disabled={point.decimals >= 6}>
            <Text style={styles.decimalsButtonText}>+</Text>
          </Pressable>
        </View>
      </View>

      <View style={styles.rowBetween}>
        <Text style={styles.subLabel}>Show on top bar</Text>
        <Switch value={point.show_on_top_bar} onValueChange={v => onPatchAndSave({show_on_top_bar: v})} />
      </View>

      <View style={styles.rowBetween}>
        <Text style={styles.subLabel}>Notify on threshold</Text>
        <Switch value={point.threshold_enabled} onValueChange={v => onPatchAndSave({threshold_enabled: v})} />
      </View>

      {point.threshold_enabled && (
        <View style={styles.thresholdRow}>
          <Pressable
            onPress={() =>
              onPatchAndSave({threshold_direction: point.threshold_direction === 'above' ? 'below' : 'above'})
            }
            style={styles.directionButton}>
            <Text style={styles.directionButtonText}>{point.threshold_direction}</Text>
          </Pressable>
          <TextInput
            style={styles.thresholdInput}
            keyboardType="numeric"
            value={String(point.threshold_value)}
            onChangeText={text => {
              const v = parseFloat(text);
              onPatch({threshold_value: Number.isFinite(v) ? v : 0});
            }}
            onBlur={onSave}
          />
        </View>
      )}
    </Animated.View>
  );
}

const TOP_BAR_BADGE_OPTIONS: {key: TopBarActionKey; label: string}[] = [
  {key: 'tokens', label: 'Token count'},
];

const TOP_BAR_ACTION_OPTIONS: {key: TopBarActionKey; label: string}[] = [
  {key: 'compact', label: 'Compact'},
  {key: 'kill', label: 'Kill'},
  {key: 'reset', label: 'Reset'},
  {key: 'delete', label: 'Delete'},
];

function formatRecency(iso: string): string {
  const ms = Date.now() - new Date(iso).getTime();
  if (ms < 0 || Number.isNaN(ms)) return 'just now';
  const secs = Math.round(ms / 1000);
  if (secs < 60) return `${secs}s ago`;
  const mins = Math.round(secs / 60);
  if (mins < 60) return `${mins}m ago`;
  const hours = Math.round(mins / 60);
  return `${hours}h ago`;
}

function makeStyles(theme: Theme) {
  return StyleSheet.create({
    scroll: {
      flex: 1,
      backgroundColor: theme.bg,
    },
    container: {
      padding: 16,
      gap: 12,
    },
    center: {
      flex: 1,
      alignItems: 'center',
      justifyContent: 'center',
    },
    error: {
      color: theme.danger,
      marginBottom: 12,
    },
    hint: {
      fontSize: 12,
      color: theme.textMuted,
    },
    decoderChips: {
      flexDirection: 'row',
      flexWrap: 'wrap',
      gap: 8,
    },
    decoderChip: {
      paddingHorizontal: 12,
      paddingVertical: 6,
      borderRadius: 16,
      borderWidth: 1,
      borderColor: theme.border,
      backgroundColor: theme.surface,
    },
    decoderChipSelected: {
      backgroundColor: theme.primary,
      borderColor: theme.primary,
    },
    decoderChipText: {
      fontSize: 13,
      color: theme.text,
    },
    decoderChipTextSelected: {
      color: theme.primaryText,
      fontWeight: '600',
    },
    card: {
      borderWidth: 1,
      borderColor: theme.border,
      borderRadius: 8,
      padding: 12,
      backgroundColor: theme.surface,
      gap: 8,
    },
    label: {
      fontSize: 14,
      fontWeight: '700',
      color: theme.text,
    },
    subLabel: {
      fontSize: 13,
      color: theme.text,
    },
    expandButton: {
      padding: 6,
    },
    rowBetween: {
      flexDirection: 'row',
      alignItems: 'center',
      justifyContent: 'space-between',
      gap: 12,
    },
    rowBetweenText: {
      flex: 1,
      minWidth: 0,
      gap: 2,
    },
    thresholdRow: {
      flexDirection: 'row',
      alignItems: 'center',
      gap: 8,
    },
    directionButton: {
      paddingHorizontal: 10,
      paddingVertical: 6,
      borderRadius: 6,
      backgroundColor: theme.surfaceAlt,
    },
    directionButtonText: {
      fontSize: 12,
      fontWeight: '600',
      color: theme.text,
    },
    labelInput: {
      flex: 1,
      maxWidth: 180,
      borderWidth: 1,
      borderColor: theme.border,
      borderRadius: 6,
      paddingHorizontal: 10,
      paddingVertical: 6,
      fontSize: 13,
      color: theme.text,
      backgroundColor: theme.surface,
      textAlign: 'right',
    },
    aliasInputRow: {
      flexDirection: 'row',
      alignItems: 'center',
      gap: 6,
    },
    promptInput: {
      minHeight: 64,
      borderWidth: 1,
      borderColor: theme.border,
      borderRadius: 6,
      paddingHorizontal: 10,
      paddingVertical: 8,
      fontSize: 13,
      color: theme.text,
      backgroundColor: theme.bg,
      textAlignVertical: 'top',
    },
    promptActions: {
      flexDirection: 'row',
      alignItems: 'center',
      justifyContent: 'space-between',
    },
    saveButton: {
      paddingHorizontal: 10,
      paddingVertical: 6,
      borderRadius: 6,
      backgroundColor: theme.primary,
    },
    saveButtonText: {
      fontSize: 12,
      fontWeight: '600',
      color: theme.primaryText,
    },
    decimalsStepper: {
      flexDirection: 'row',
      alignItems: 'center',
      gap: 10,
    },
    decimalsButton: {
      width: 28,
      height: 28,
      borderRadius: 6,
      backgroundColor: theme.surfaceAlt,
      alignItems: 'center',
      justifyContent: 'center',
    },
    decimalsButtonDisabled: {
      opacity: 0.4,
    },
    decimalsButtonText: {
      fontSize: 16,
      fontWeight: '700',
      color: theme.text,
    },
    decimalsValue: {
      fontSize: 13,
      fontWeight: '600',
      color: theme.text,
      minWidth: 14,
      textAlign: 'center',
    },
    thresholdInput: {
      flex: 1,
      borderWidth: 1,
      borderColor: theme.border,
      borderRadius: 6,
      paddingHorizontal: 10,
      paddingVertical: 6,
      fontSize: 14,
      color: theme.text,
      backgroundColor: theme.surface,
    },
    divider: {
      height: 1,
      backgroundColor: theme.border,
    },
    colorRow: {
      flexDirection: 'row',
      gap: 8,
    },
    colorSwatch: {
      width: 26,
      height: 26,
      borderRadius: 13,
      alignItems: 'center',
      justifyContent: 'center',
    },
    trashButton: {
      padding: 6,
    },
    dragHandle: {
      padding: 4,
    },
    topBarList: {},
    topBarRow: {
      height: TOP_BAR_ROW_HEIGHT - 6,
      marginBottom: 6,
      flexDirection: 'row',
      alignItems: 'center',
      gap: 8,
      paddingRight: 4,
      borderRadius: 6,
      borderWidth: 1,
      borderColor: 'transparent',
      backgroundColor: theme.surfaceAlt,
    },
    topBarRowDragging: {
      zIndex: 10,
      elevation: 6,
      shadowColor: '#000',
      shadowOpacity: 0.25,
      shadowRadius: 6,
      shadowOffset: {width: 0, height: 2},
      borderColor: theme.primary,
    },
    topBarHandle: {
      width: 36,
      height: '100%',
      alignItems: 'center',
      justifyContent: 'center',
    },
    topBarRemove: {
      padding: 8,
    },
    topBarRowLabel: {
      flex: 1,
      minWidth: 0,
      fontSize: 13,
      fontWeight: '600',
      color: theme.text,
    },
    topBarRowValue: {
      fontSize: 13,
      fontWeight: '700',
      color: theme.text,
    },
  });
}
