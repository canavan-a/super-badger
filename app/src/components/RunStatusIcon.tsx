import React, {useEffect, useRef, useState} from 'react';
import {Animated, Easing, Platform, StyleSheet, View} from 'react-native';
import Svg, {Circle, Path} from 'react-native-svg';

import {Theme} from '../theme';
import {useReduceMotion} from '../useReduceMotion';

export type RunState = 'running' | 'done' | 'error' | 'stopped';

// Drawn in a 16-unit box.
const RADIUS = 6.5;
const RING = 2 * Math.PI * RADIUS;
// How much of the ring shows while running.
const ARC = 0.28;
const CHECK = {d: 'M5.2 8.3 L7.2 10.3 L10.9 6.2', length: 8.4};
const CROSS = {d: 'M6 6 L10 10 M10 6 L6 10', length: 5.7};
const SPIN_MS = 900;
const SETTLE_MS = 450;

const clamp = (v: number) => Math.min(1, Math.max(0, v));
const easeOut = (v: number) => 1 - Math.pow(1 - clamp(v), 3);

// A command's status as one shape: an arc circling while it runs, which
// closes into a ring and draws its check or cross when it ends. Only a run
// that ends on screen plays that; history is drawn already settled.
export function RunStatusIcon({
  state,
  theme,
  size = 16,
}: {
  state: RunState;
  theme: Theme;
  size?: number;
}): React.JSX.Element {
  const reduceMotion = useReduceMotion();
  const running = state === 'running';
  const spin = useRef(new Animated.Value(0)).current;
  // 0: the running arc. 1: the closed ring with its mark drawn.
  const [settled, setSettled] = useState(running ? 0 : 1);

  useEffect(() => {
    if (!running || reduceMotion) return;
    spin.setValue(0);
    const loop = Animated.loop(
      Animated.timing(spin, {
        toValue: 1,
        duration: SPIN_MS,
        easing: Easing.linear,
        useNativeDriver: Platform.OS !== 'web',
      }),
    );
    loop.start();
    return () => loop.stop();
  }, [running, reduceMotion, spin]);

  const wasRunning = useRef(running);
  useEffect(() => {
    const ended = wasRunning.current && !running;
    wasRunning.current = running;
    if (!ended || reduceMotion) {
      setSettled(running ? 0 : 1);
      return;
    }
    // Redrawn per frame, like SailingSpinner, but only for SETTLE_MS.
    let raf = 0;
    const t0 = Date.now();
    const step = () => {
      const t = clamp((Date.now() - t0) / SETTLE_MS);
      setSettled(t);
      if (t < 1) raf = requestAnimationFrame(step);
    };
    raf = requestAnimationFrame(step);
    return () => cancelAnimationFrame(raf);
  }, [running, reduceMotion]);

  const color =
    state === 'done'
      ? theme.success
      : state === 'error'
        ? theme.danger
        : state === 'running'
          ? theme.primary
          : theme.textMuted;
  const mark = state === 'done' ? CHECK : state === 'error' ? CROSS : null;
  // The ring closes over the first half; the mark follows, overlapping it.
  const ring = ARC + (1 - ARC) * easeOut(settled / 0.55);
  const drawn = easeOut((settled - 0.4) / 0.6);
  const rotate = spin.interpolate({inputRange: [0, 1], outputRange: ['0deg', '360deg']});

  return (
    <View style={{width: size, height: size}} accessibilityLabel={state} pointerEvents="none">
      <Animated.View style={[StyleSheet.absoluteFill, {transform: [{rotate}]}]}>
        <Svg width={size} height={size} viewBox="0 0 16 16">
          {running && (
            <Circle cx={8} cy={8} r={RADIUS} fill="none" stroke={color} strokeOpacity={0.2} strokeWidth={1.5} />
          )}
          <Circle
            cx={8}
            cy={8}
            r={RADIUS}
            fill={color}
            fillOpacity={mark ? 0.16 * drawn : 0}
            stroke={color}
            strokeWidth={1.5}
            strokeLinecap="round"
            strokeDasharray={ring < 1 ? `${RING * ring} ${RING}` : undefined}
          />
        </Svg>
      </Animated.View>
      {mark && drawn > 0 && (
        <Svg style={StyleSheet.absoluteFill} width={size} height={size} viewBox="0 0 16 16">
          <Path
            d={mark.d}
            fill="none"
            stroke={color}
            strokeWidth={1.6}
            strokeLinecap="round"
            strokeLinejoin="round"
            strokeDasharray={drawn < 1 ? `${mark.length * drawn} ${mark.length}` : undefined}
          />
        </Svg>
      )}
    </View>
  );
}
