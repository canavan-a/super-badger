import React, {useEffect, useMemo, useState} from 'react';
import {Pressable, StyleSheet, Text, View} from 'react-native';

import {SANS} from '../fonts';
import type {BackgroundJob} from '../chat';
import {platformConfirm} from '../platformConfirm';
import {Theme} from '../theme';
import {Icon} from './Icon';
import {RunStatusIcon} from './RunStatusIcon';

// The short tag in front of a job's label.
export function jobKindTag(kind: string): string {
  switch (kind) {
    case 'shell':
      return 'shell';
    case 'subagent':
      return 'agent';
    case 'image':
      return 'image';
    case 'video':
      return 'video';
    case 'codemode':
      return 'script';
    default:
      return kind || 'job';
  }
}

// "8s", "4m 05s", "1h 02m".
export function formatElapsed(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, '0')}s`;
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, '0')}m`;
}

// The one-line summary on the collapsed bar.
export function jobsSummary(jobs: BackgroundJob[]): string {
  const running = jobs.filter(j => j.status === 'running').length;
  const finished = jobs.length - running;
  const parts: string[] = [];
  if (running) parts.push(`${running} running`);
  if (finished) parts.push(`${finished} finished`);
  return `${jobs.length === 1 ? '1 background job' : `${jobs.length} background jobs`} · ${parts.join(', ')}`;
}

// The station's background jobs (opencode's shell commands left running,
// subagents, image/video generations, scripts), as a bar over the composer:
// a one-line summary, tapped open into the list. Each running job can be
// stopped. Hidden while there are none.
export function BackgroundJobs({
  jobs,
  onCancel,
  theme,
}: {
  jobs: BackgroundJob[];
  onCancel: (id: string) => void;
  theme: Theme;
}): React.JSX.Element | null {
  const styles = useMemo(() => makeStyles(theme), [theme]);
  const [open, setOpen] = useState(false);
  const running = jobs.some(j => j.status === 'running');

  // Ticks the elapsed times while the list is open and something runs.
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    if (!open || !running) return;
    setNow(Date.now());
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, [open, running]);

  if (jobs.length === 0) return null;

  const stop = (job: BackgroundJob) =>
    platformConfirm('Stop background job?', `Stop ${jobKindTag(job.kind)}: ${job.label}?`, 'Stop', () =>
      onCancel(job.id),
    );

  return (
    <View style={styles.root}>
      <Pressable
        style={styles.bar}
        onPress={() => setOpen(o => !o)}
        accessibilityRole="button"
        accessibilityState={{expanded: open}}
        accessibilityLabel={`${jobsSummary(jobs)}. ${open ? 'Hide' : 'Show'} list`}>
        <View style={[styles.dot, running ? styles.dotRunning : styles.dotIdle]} />
        <Text style={styles.barText} numberOfLines={1}>
          {jobsSummary(jobs)}
        </Text>
        <View style={open ? styles.chevronOpen : undefined}>
          <Icon name="chevron-down" size={14} color={theme.textMuted} />
        </View>
      </Pressable>
      {open &&
        jobs.map(job => {
          const isRunning = job.status === 'running';
          const end = job.time.completed || now;
          const status = isRunning
            ? formatElapsed(end - job.time.started)
            : job.status === 'completed'
              ? 'done'
              : job.status === 'cancelled'
                ? 'stopped'
                : 'failed';
          return (
            <View key={job.id} style={styles.row}>
              <Text style={styles.tag}>{jobKindTag(job.kind)}</Text>
              <Text style={[styles.label, !isRunning && styles.labelDone]} numberOfLines={1}>
                {job.label}
              </Text>
              {!isRunning && (
                <RunStatusIcon
                  state={job.status === 'completed' ? 'done' : job.status === 'cancelled' ? 'stopped' : 'error'}
                  theme={theme}
                  size={13}
                />
              )}
              <Text style={[styles.status, job.status === 'error' && styles.statusError]}>{status}</Text>
              {isRunning ? (
                <Pressable
                  onPress={() => stop(job)}
                  hitSlop={8}
                  accessibilityRole="button"
                  accessibilityLabel={`Stop ${job.label}`}>
                  <Icon name="stop" size={12} color={theme.danger} />
                </Pressable>
              ) : (
                <View style={styles.stopSpacer} />
              )}
            </View>
          );
        })}
    </View>
  );
}

function makeStyles(theme: Theme) {
  return StyleSheet.create({
    root: {
      marginHorizontal: 12,
      marginTop: 8,
      borderRadius: 8,
      borderWidth: 1,
      borderColor: theme.border,
      backgroundColor: theme.surface,
      overflow: 'hidden',
    },
    bar: {
      flexDirection: 'row',
      alignItems: 'center',
      gap: 8,
      paddingHorizontal: 10,
      paddingVertical: 6,
    },
    dot: {
      width: 7,
      height: 7,
      borderRadius: 4,
    },
    dotRunning: {
      backgroundColor: theme.success,
    },
    dotIdle: {
      backgroundColor: theme.textMuted,
    },
    barText: {
      flex: 1,
      fontFamily: SANS,
      fontSize: 12,
      color: theme.textMuted,
    },
    chevronOpen: {
      transform: [{rotate: '180deg'}],
    },
    row: {
      flexDirection: 'row',
      alignItems: 'center',
      gap: 8,
      paddingHorizontal: 10,
      paddingVertical: 6,
      borderTopWidth: 1,
      borderTopColor: theme.border,
    },
    tag: {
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
    label: {
      flex: 1,
      minWidth: 0,
      fontFamily: SANS,
      fontSize: 12,
      color: theme.text,
    },
    labelDone: {
      color: theme.textMuted,
    },
    status: {
      fontFamily: SANS,
      fontSize: 11,
      color: theme.textMuted,
      fontVariant: ['tabular-nums'],
    },
    statusError: {
      color: theme.danger,
    },
    stopSpacer: {
      width: 12,
    },
  });
}
