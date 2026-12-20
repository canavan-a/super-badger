import React, {useMemo, useRef, useState} from 'react';
import {
  ActivityIndicator,
  Animated,
  GestureResponderEvent,
  Image,
  LayoutChangeEvent,
  NativeTouchEvent,
  PanResponder,
  PanResponderGestureState,
  Pressable,
  StyleSheet,
  Text,
  View,
} from 'react-native';

import {Icon} from './Icon';

// Zoom limits: pinching past them rubber-bands, then settles back inside.
const MAX_SCALE = 5;
const DOUBLE_TAP_SCALE = 2.5;
// A touch that moves less than this, and lifts within TAP_MS, is a tap.
const TAP_SLOP = 10;
const TAP_MS = 250;
// A second tap within this long, and this close, is a double tap.
const DOUBLE_TAP_MS = 280;
const DOUBLE_TAP_SLOP = 40;
// Unzoomed, a vertical drag past this (or a fling) dismisses the image.
const DISMISS_DISTANCE = 120;
const DISMISS_VELOCITY = 0.9;

type Mode = 'none' | 'dismiss' | 'pan' | 'pinch';

const distance = (a: NativeTouchEvent, b: NativeTouchEvent) => Math.hypot(a.pageX - b.pageX, a.pageY - b.pageY);

// A full-screen image (shown inside a Modal): pinch to zoom around the
// fingers, double tap to zoom in on a spot (or back out), drag to pan while
// zoomed, and, unzoomed, drag it up or down to fling it away. A single tap
// on an unzoomed image closes it, as does the close button. With onDownload,
// a download button beside it saves the image (see imageDownload.ts).
//
// Built on PanResponder and Animated (no gesture library): every transform
// runs on the native driver, and the gesture math tracks the current values
// in refs, since an Animated.Value can't be read back synchronously.
export function ImageViewer({
  uri,
  aspect,
  onClose,
  onDownload,
}: {
  uri: string;
  // The image's width / height, once known; until then it's fitted square.
  aspect: number | null;
  onClose: () => void;
  onDownload?: () => Promise<void>;
}): React.JSX.Element {
  const [save, setSave] = useState<{state: 'idle' | 'saving' | 'saved' | 'error'; error?: string}>({state: 'idle'});
  const download = () => {
    if (!onDownload || save.state === 'saving') return;
    setSave({state: 'saving'});
    onDownload().then(
      () => setSave({state: 'saved'}),
      (e: unknown) => setSave({state: 'error', error: e instanceof Error ? e.message : String(e)}),
    );
  };
  const [size, setSize] = useState({width: 0, height: 0});
  const sizeRef = useRef(size);
  sizeRef.current = size;
  const aspectRef = useRef(aspect);
  aspectRef.current = aspect;

  const scale = useRef(new Animated.Value(1)).current;
  const tx = useRef(new Animated.Value(0)).current;
  const ty = useRef(new Animated.Value(0)).current;
  const dismissY = useRef(new Animated.Value(0)).current;
  // Mirrors of scale/tx/ty, for the gesture math.
  const cur = useRef({s: 1, x: 0, y: 0});
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  const responder = useMemo(() => {
    const set = (s: number, x: number, y: number) => {
      cur.current = {s, x, y};
      scale.setValue(s);
      tx.setValue(x);
      ty.setValue(y);
    };
    const animateTo = (s: number, x: number, y: number) => {
      cur.current = {s, x, y};
      const spring = (v: Animated.Value, to: number) =>
        Animated.spring(v, {
          toValue: to,
          useNativeDriver: true,
          bounciness: 0,
          speed: 18,
        });
      Animated.parallel([spring(scale, s), spring(tx, x), spring(ty, y)]).start();
    };

    // The image's on-screen size at scale 1: fitted inside the screen.
    const fitted = () => {
      const {width: W, height: H} = sizeRef.current;
      const a = aspectRef.current ?? 1;
      return W / H > a ? {w: H * a, h: H} : {w: W, h: W / a};
    };
    // How far the image may move from center at scale s, each way, before
    // an edge comes inside the screen.
    const bounds = (s: number) => {
      const {width: W, height: H} = sizeRef.current;
      const {w, h} = fitted();
      return {x: Math.max(0, (w * s - W) / 2), y: Math.max(0, (h * s - H) / 2)};
    };
    const clamp = (v: number, lim: number) => Math.min(lim, Math.max(-lim, v));
    // Past a bound, a drag moves at a third of the finger's pace.
    const rubber = (v: number, lim: number) =>
      Math.abs(v) <= lim ? v : Math.sign(v) * (lim + (Math.abs(v) - lim) / 3);
    // A screen point relative to the screen's center (the transform origin).
    const fromCenter = (pageX: number, pageY: number) => ({
      x: pageX - sizeRef.current.width / 2,
      y: pageY - sizeRef.current.height / 2,
    });

    // Back inside the limits after a gesture: scale within [1, MAX_SCALE],
    // and no gap at an edge.
    const settle = () => {
      let {s, x, y} = cur.current;
      if (s <= 1.01) {
        animateTo(1, 0, 0);
        return;
      }
      if (s > MAX_SCALE) {
        // Shrink toward the center of the screen, keeping that spot still.
        x *= MAX_SCALE / s;
        y *= MAX_SCALE / s;
        s = MAX_SCALE;
      }
      const b = bounds(s);
      animateTo(s, clamp(x, b.x), clamp(y, b.y));
    };

    // Zooms to DOUBLE_TAP_SCALE keeping the tapped spot under the finger,
    // or back out to fit.
    const toggleZoom = (pageX: number, pageY: number) => {
      if (cur.current.s > 1.01) {
        animateTo(1, 0, 0);
        return;
      }
      const s = DOUBLE_TAP_SCALE;
      const p = fromCenter(pageX, pageY);
      const b = bounds(s);
      animateTo(s, clamp(p.x * (1 - s), b.x), clamp(p.y * (1 - s), b.y));
    };

    const flingAway = (direction: number) => {
      Animated.timing(dismissY, {
        toValue: direction * sizeRef.current.height,
        duration: 180,
        useNativeDriver: true,
      }).start(() => onCloseRef.current());
    };

    // One gesture, from first touch to last lift.
    const g = {
      mode: 'none' as Mode,
      start: 0,
      moved: false,
      // Baselines, reset whenever the number of fingers changes.
      px: 0,
      py: 0,
      s0: 1,
      x0: 0,
      y0: 0,
      f0x: 0,
      f0y: 0,
      d0: 1,
    };
    const lastTap = {at: 0, x: 0, y: 0};
    let singleTapTimer: ReturnType<typeof setTimeout> | null = null;

    const beginPan = (t: NativeTouchEvent) => {
      g.px = t.pageX;
      g.py = t.pageY;
      g.x0 = cur.current.x;
      g.y0 = cur.current.y;
      g.mode = 'none'; // decided by the first move: pan if zoomed, else dismiss
    };
    const beginPinch = (a: NativeTouchEvent, b: NativeTouchEvent) => {
      g.mode = 'pinch';
      g.moved = true;
      g.s0 = cur.current.s;
      g.x0 = cur.current.x;
      g.y0 = cur.current.y;
      const f = fromCenter((a.pageX + b.pageX) / 2, (a.pageY + b.pageY) / 2);
      g.f0x = f.x;
      g.f0y = f.y;
      g.d0 = Math.max(1, distance(a, b));
      dismissY.setValue(0);
    };

    const onTap = (pageX: number, pageY: number) => {
      const now = Date.now();
      if (now - lastTap.at < DOUBLE_TAP_MS && Math.hypot(pageX - lastTap.x, pageY - lastTap.y) < DOUBLE_TAP_SLOP) {
        if (singleTapTimer) {
          clearTimeout(singleTapTimer);
        }
        singleTapTimer = null;
        lastTap.at = 0;
        toggleZoom(pageX, pageY);
        return;
      }
      lastTap.at = now;
      lastTap.x = pageX;
      lastTap.y = pageY;
      // A single tap closes an unzoomed image, once it's clear no second
      // tap is coming.
      if (singleTapTimer) {
        clearTimeout(singleTapTimer);
      }
      singleTapTimer = setTimeout(() => {
        singleTapTimer = null;
        if (cur.current.s <= 1.01) {
          onCloseRef.current();
        }
      }, DOUBLE_TAP_MS);
    };

    return PanResponder.create({
      onStartShouldSetPanResponder: () => true,
      onMoveShouldSetPanResponder: () => true,
      onPanResponderTerminationRequest: () => false,
      onPanResponderGrant: (e: GestureResponderEvent) => {
        const touches = e.nativeEvent.touches;
        g.start = Date.now();
        g.moved = false;
        if (touches.length >= 2) {
          beginPinch(touches[0], touches[1]);
        } else {
          beginPan(e.nativeEvent);
        }
      },
      onPanResponderMove: (e: GestureResponderEvent) => {
        const touches = e.nativeEvent.touches;
        if (touches.length >= 2) {
          if (g.mode !== 'pinch') {
            beginPinch(touches[0], touches[1]);
          }
          const [a, b] = touches;
          const s = g.s0 * (distance(a, b) / g.d0);
          // Under 1, resist: it springs back to fit on release.
          const shown = s < 1 ? 1 - (1 - s) / 3 : s;
          const f = fromCenter((a.pageX + b.pageX) / 2, (a.pageY + b.pageY) / 2);
          // The spot that was under the fingers stays under them as they
          // spread and move.
          const k = shown / g.s0;
          set(shown, f.x - (g.f0x - g.x0) * k, f.y - (g.f0y - g.y0) * k);
          return;
        }
        if (touches.length === 0) {
          return;
        }
        if (g.mode === 'pinch') {
          // Down to one finger: carry on as a pan from here.
          beginPan(touches[0]);
          g.mode = 'pan';
        }
        const t = touches[0];
        const dx = t.pageX - g.px;
        const dy = t.pageY - g.py;
        if (!g.moved && Math.hypot(dx, dy) < TAP_SLOP) {
          return;
        }
        g.moved = true;
        if (g.mode === 'none') {
          g.mode = cur.current.s > 1.01 ? 'pan' : 'dismiss';
        }
        if (g.mode === 'dismiss') {
          dismissY.setValue(dy);
        } else {
          const b = bounds(cur.current.s);
          set(cur.current.s, rubber(g.x0 + dx, b.x), rubber(g.y0 + dy, b.y));
        }
      },
      onPanResponderRelease: (e: GestureResponderEvent, gs: PanResponderGestureState) => {
        if (!g.moved && Date.now() - g.start < TAP_MS) {
          onTap(e.nativeEvent.pageX, e.nativeEvent.pageY);
          return;
        }
        if (g.mode === 'dismiss') {
          if (Math.abs(gs.dy) > DISMISS_DISTANCE || Math.abs(gs.vy) > DISMISS_VELOCITY) {
            flingAway(Math.sign(gs.vy || gs.dy) || 1);
          } else {
            Animated.spring(dismissY, {
              toValue: 0,
              useNativeDriver: true,
              bounciness: 4,
            }).start();
          }
          return;
        }
        settle();
      },
      onPanResponderTerminate: () => {
        Animated.spring(dismissY, {toValue: 0, useNativeDriver: true}).start();
        settle();
      },
    });
  }, [scale, tx, ty, dismissY]);

  const onLayout = (e: LayoutChangeEvent) => {
    const {width, height} = e.nativeEvent.layout;
    setSize(prev => (prev.width === width && prev.height === height ? prev : {width, height}));
  };

  // The image box at scale 1, fitted to the screen, so the pan bounds match
  // what's drawn.
  const a = aspect ?? 1;
  const fit =
    size.width && size.height
      ? size.width / size.height > a
        ? {width: size.height * a, height: size.height}
        : {width: size.width, height: size.width / a}
      : {width: 0, height: 0};

  // The backdrop fades as the image is dragged away.
  const backdropOpacity = dismissY.interpolate({
    inputRange: [-400, 0, 400],
    outputRange: [0.15, 1, 0.15],
    extrapolate: 'clamp',
  });

  return (
    <View style={styles.root} onLayout={onLayout}>
      <Animated.View style={[StyleSheet.absoluteFill, styles.backdrop, {opacity: backdropOpacity}]} />
      <View style={styles.stage} {...responder.panHandlers}>
        <Animated.View
          style={{
            transform: [{translateY: dismissY}, {translateX: tx}, {translateY: ty}, {scale}],
          }}>
          <Image source={{uri}} style={fit} resizeMode="contain" accessibilityIgnoresInvertColors />
        </Animated.View>
      </View>
      <View style={styles.actions}>
        {onDownload && (
          <Pressable
            style={styles.action}
            onPress={download}
            disabled={save.state === 'saving'}
            accessibilityRole="button"
            accessibilityLabel={save.state === 'saved' ? 'Image saved' : 'Download image'}
            hitSlop={8}>
            {save.state === 'saving' ? (
              <ActivityIndicator color="#fff" />
            ) : (
              <Icon name={save.state === 'saved' ? 'check' : 'download'} size={22} color="#fff" />
            )}
          </Pressable>
        )}
        <Pressable
          style={styles.action}
          onPress={onClose}
          accessibilityRole="button"
          accessibilityLabel="Close image"
          hitSlop={8}>
          <Icon name="close" size={22} color="#fff" />
        </Pressable>
      </View>
      {(save.state === 'saved' || save.state === 'error') && (
        <Text
          style={[styles.toast, save.state === 'error' && styles.toastError]}
          onPress={() => setSave({state: 'idle'})}
          accessibilityLiveRegion="polite">
          {save.state === 'saved' ? 'Image saved' : `Couldn't save: ${save.error}`}
        </Text>
      )}
    </View>
  );
}

const styles = StyleSheet.create({
  root: {
    flex: 1,
  },
  backdrop: {
    backgroundColor: 'rgba(0,0,0,0.92)',
  },
  stage: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    overflow: 'hidden',
  },
  actions: {
    position: 'absolute',
    top: 36,
    right: 16,
    flexDirection: 'row',
    gap: 8,
  },
  action: {
    padding: 8,
    minWidth: 38,
    alignItems: 'center',
  },
  toast: {
    position: 'absolute',
    bottom: 40,
    alignSelf: 'center',
    maxWidth: '85%',
    color: '#fff',
    fontSize: 13,
    backgroundColor: 'rgba(40,40,40,0.9)',
    paddingHorizontal: 14,
    paddingVertical: 8,
    borderRadius: 16,
    overflow: 'hidden',
  },
  toastError: {
    backgroundColor: 'rgba(160,30,30,0.9)',
  },
});
