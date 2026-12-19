import React, {useEffect, useMemo, useState} from 'react';
import {ActivityIndicator, Pressable, ScrollView, StyleSheet, Switch, Text, TextInput, View} from 'react-native';

import {
  createDecoder,
  deleteDecoder,
  ImageDecoder,
  listDecoders,
  listProviders,
  OpencodeProvider,
  setDefaultDecoder,
  updateDecoder,
} from '../api';
import {Icon} from '../components/Icon';
import {platformConfirm} from '../platformConfirm';
import {Route} from '../routes';
import {Theme, useTheme} from '../theme';

// Image decode models (see api.ImageDecoder): + → "New image decode model"
// adds one, its settings page edits it. Only models whose /providers
// modalities take image input can be picked.

// The providers' models that take image input, per provider.
function visionModels(providers: OpencodeProvider[]): {provider: string; models: string[]}[] {
  return providers
    .map(p => ({
      provider: p.id,
      models: Object.entries(p.models ?? {})
        .filter(([, m]) => m.modalities?.input?.includes('image'))
        .map(([id]) => id),
    }))
    .filter(p => p.models.length > 0);
}

export function AddDecoderScreen({onNavigate}: {onNavigate: (route: Route) => void}): React.JSX.Element {
  const theme = useTheme();
  const styles = useMemo(() => makeStyles(theme), [theme]);

  const [name, setName] = useState('');
  const [prompt, setPrompt] = useState('');
  const [defaultPrompt, setDefaultPrompt] = useState('');
  const [options, setOptions] = useState<{provider: string; models: string[]}[]>([]);
  const [loading, setLoading] = useState(true);
  const [providerId, setProviderId] = useState<string | null>(null);
  const [modelId, setModelId] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    Promise.all([listProviders(), listDecoders()])
      .then(([p, d]) => {
        setOptions(visionModels(p.providers ?? []));
        setDefaultPrompt(d.default_prompt);
      })
      .catch(err => setError(String(err)))
      .finally(() => setLoading(false));
  }, []);

  const models = options.find(o => o.provider === providerId)?.models ?? [];
  const canSave = name.trim() && providerId && modelId;

  const submit = async () => {
    if (!providerId || !modelId) return;
    setSaving(true);
    setError(null);
    try {
      await createDecoder({name: name.trim(), provider_id: providerId, model_id: modelId, prompt: prompt.trim()});
      onNavigate({name: 'stations'});
    } catch (err) {
      setError(String(err));
    } finally {
      setSaving(false);
    }
  };

  return (
    <ScrollView style={styles.scroll} contentContainerStyle={styles.container}>
      <Text style={styles.title}>New image decode model</Text>
      <Text style={styles.hint}>
        A vision model that describes images for stations whose own model can't see them. The description is
        passed on to the station's model as text.
      </Text>

      <View style={styles.field}>
        <Text style={styles.label}>Name</Text>
        <TextInput
          style={styles.input}
          value={name}
          onChangeText={setName}
          placeholder="Qwen3-VL 8B"
          placeholderTextColor={theme.textMuted}
          autoCorrect={false}
        />
      </View>

      <View style={styles.field}>
        <Text style={styles.label}>Provider</Text>
        {loading && <ActivityIndicator color={theme.text} />}
        {!loading && options.length === 0 && (
          <Text style={styles.hint}>No model in opencode's config takes image input.</Text>
        )}
        <View style={styles.chipRow}>
          {options.map(o => (
            <Chip
              key={o.provider}
              label={o.provider}
              selected={providerId === o.provider}
              onPress={() => {
                setProviderId(o.provider);
                setModelId(o.models.length === 1 ? o.models[0] : null);
              }}
              styles={styles}
            />
          ))}
        </View>
      </View>

      {providerId && (
        <View style={styles.field}>
          <Text style={styles.label}>Model</Text>
          <View style={styles.chipRow}>
            {models.map(id => (
              <Chip key={id} label={id} selected={modelId === id} onPress={() => setModelId(id)} styles={styles} />
            ))}
          </View>
        </View>
      )}

      <View style={styles.field}>
        <Text style={styles.label}>Prompt (optional)</Text>
        <TextInput
          style={[styles.input, styles.promptInput]}
          value={prompt}
          onChangeText={setPrompt}
          placeholder={defaultPrompt}
          placeholderTextColor={theme.textMuted}
          multiline
        />
        <Text style={styles.hint}>What the model is asked about each image. Empty uses the default shown.</Text>
      </View>

      {error && <Text style={styles.error}>{error}</Text>}

      <Pressable style={[styles.button, !canSave && styles.buttonDisabled]} disabled={!canSave || saving} onPress={submit}>
        {saving ? (
          <ActivityIndicator color={theme.primaryText} />
        ) : (
          <Text style={styles.buttonText}>Add image decode model</Text>
        )}
      </Pressable>
    </ScrollView>
  );
}

export function DecoderSettingsScreen({
  decoderId,
  onNavigate,
}: {
  decoderId: number;
  onNavigate: (route: Route) => void;
}): React.JSX.Element {
  const theme = useTheme();
  const styles = useMemo(() => makeStyles(theme), [theme]);

  const [decoder, setDecoder] = useState<ImageDecoder | null>(null);
  const [defaultPrompt, setDefaultPrompt] = useState('');
  const [nameDraft, setNameDraft] = useState('');
  const [promptDraft, setPromptDraft] = useState('');
  const [numbers, setNumbers] = useState({max_tokens: '', temperature: '', timeout_seconds: ''});
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    listDecoders()
      .then(res => {
        const d = res.decoders.find(x => x.id === decoderId) ?? null;
        setDefaultPrompt(res.default_prompt);
        setDecoder(d);
        setNameDraft(d?.name ?? '');
        setPromptDraft(d?.prompt ?? '');
        if (d) {
          setNumbers({
            max_tokens: String(d.max_tokens),
            temperature: String(d.temperature),
            timeout_seconds: String(d.timeout_seconds),
          });
        }
        if (!d) setError('This image decode model no longer exists.');
      })
      .catch(err => setError(String(err)));
  }, [decoderId]);

  const save = async (updates: Parameters<typeof updateDecoder>[1]) => {
    setError(null);
    try {
      setDecoder(await updateDecoder(decoderId, updates));
    } catch (err) {
      setError(String(err));
    }
  };

  const saveNumbers = () => {
    const parsed = {
      max_tokens: parseInt(numbers.max_tokens, 10),
      temperature: parseFloat(numbers.temperature),
      timeout_seconds: parseInt(numbers.timeout_seconds, 10),
    };
    if (Object.values(parsed).some(n => Number.isNaN(n))) {
      setError('Length, temperature and timeout must be numbers.');
      return;
    }
    save(parsed);
  };

  const makeDefault = async () => {
    setError(null);
    try {
      setDecoder(await setDefaultDecoder(decoderId));
    } catch (err) {
      setError(String(err));
    }
  };

  const remove = () =>
    platformConfirm(
      'Delete image decode model',
      `Delete "${decoder?.name}"? Stations bound to it go back to the default.`,
      'Delete',
      async () => {
        try {
          await deleteDecoder(decoderId);
          onNavigate({name: 'stations'});
        } catch (err) {
          setError(String(err));
        }
      },
    );

  if (!decoder) {
    return (
      <View style={[styles.scroll, styles.center]}>
        {error ? <Text style={styles.error}>{error}</Text> : <ActivityIndicator color={theme.text} />}
      </View>
    );
  }

  return (
    <ScrollView style={styles.scroll} contentContainerStyle={styles.container}>
      <Text style={styles.title}>{decoder.name}</Text>
      <Text style={styles.hint}>
        {decoder.provider_id} / {decoder.model_id}
      </Text>

      <View style={styles.field}>
        <Text style={styles.label}>Name</Text>
        <TextInput
          style={styles.input}
          value={nameDraft}
          onChangeText={setNameDraft}
          onBlur={() => nameDraft.trim() && nameDraft.trim() !== decoder.name && save({name: nameDraft.trim()})}
          autoCorrect={false}
        />
      </View>

      <View style={styles.field}>
        <Text style={styles.label}>Prompt</Text>
        <TextInput
          style={[styles.input, styles.promptInput]}
          value={promptDraft}
          onChangeText={setPromptDraft}
          placeholder={defaultPrompt}
          placeholderTextColor={theme.textMuted}
          multiline
        />
        <View style={styles.rowBetween}>
          <Text style={styles.hint}>Empty uses the default shown.</Text>
          <Pressable style={styles.smallButton} onPress={() => save({prompt: promptDraft.trim()})}>
            <Text style={styles.smallButtonText}>Save</Text>
          </Pressable>
        </View>
      </View>

      <View style={styles.field}>
        <Text style={styles.label}>Request</Text>
        <View style={styles.numberRow}>
          {(
            [
              ['max_tokens', 'Max length (tokens)'],
              ['temperature', 'Temperature'],
              ['timeout_seconds', 'Timeout (s)'],
            ] as const
          ).map(([key, label]) => (
            <View key={key} style={styles.flex}>
              <Text style={styles.hint}>{label}</Text>
              <TextInput
                style={styles.input}
                value={numbers[key]}
                onChangeText={v => setNumbers(n => ({...n, [key]: v}))}
                keyboardType="numeric"
              />
            </View>
          ))}
        </View>
        <View style={styles.rowBetween}>
          <Text style={styles.hint}>The timeout covers the model loading, if it has to.</Text>
          <Pressable style={styles.smallButton} onPress={saveNumbers}>
            <Text style={styles.smallButtonText}>Save</Text>
          </Pressable>
        </View>
      </View>

      <View style={[styles.field, styles.rowBetween]}>
        <View style={styles.flex}>
          <Text style={styles.label}>Default</Text>
          <Text style={styles.hint}>Used by every station that isn't bound to its own.</Text>
        </View>
        {decoder.is_default ? (
          <Text style={styles.badge}>Default</Text>
        ) : (
          <Pressable style={styles.smallButton} onPress={makeDefault}>
            <Text style={styles.smallButtonText}>Make default</Text>
          </Pressable>
        )}
      </View>

      <View style={[styles.field, styles.rowBetween]}>
        <View style={styles.flex}>
          <Text style={styles.label}>Hidden</Text>
          <Text style={styles.hint}>Off the home screen. It still decodes for the stations that use it.</Text>
        </View>
        <Switch value={decoder.hidden} onValueChange={hidden => save({hidden})} />
      </View>

      {error && <Text style={styles.error}>{error}</Text>}

      <Pressable style={[styles.button, styles.dangerButton]} onPress={remove}>
        <Text style={styles.buttonText}>Delete</Text>
      </Pressable>
    </ScrollView>
  );
}

// The decoders as rows: name, model, and the default marked. Tapping a row
// makes it the default; the gear opens its settings. Used on the home
// screen (visible ones) and in Settings → Stations (all, with Hidden
// switches).
export function DecoderList({
  decoders,
  onChanged,
  onOpen,
  showHiddenSwitch,
}: {
  decoders: ImageDecoder[];
  onChanged: () => void;
  onOpen: (id: number) => void;
  showHiddenSwitch?: boolean;
}): React.JSX.Element {
  const theme = useTheme();
  const styles = useMemo(() => makeStyles(theme), [theme]);
  const [error, setError] = useState<string | null>(null);

  const run = (p: Promise<unknown>) =>
    p.then(() => setError(null), err => setError(String(err))).finally(onChanged);

  return (
    <View style={styles.listGap}>
      {decoders.map(d => (
        <Pressable
          key={d.id}
          style={[styles.decoderRow, d.is_default && styles.decoderRowDefault]}
          onPress={() => (d.is_default ? onOpen(d.id) : run(setDefaultDecoder(d.id)))}
          onLongPress={() => onOpen(d.id)}
          accessibilityLabel={d.is_default ? `${d.name}, default image decode model` : `Make ${d.name} the default`}>
          <View style={styles.flex}>
            <Text style={styles.decoderName}>{d.name}</Text>
            <Text style={styles.hint} numberOfLines={1}>
              {d.provider_id} / {d.model_id}
            </Text>
          </View>
          {d.is_default ? <Text style={styles.badge}>Default</Text> : <Text style={styles.hint}>Tap: default</Text>}
          {showHiddenSwitch ? (
            <Switch value={!d.hidden} onValueChange={shown => run(updateDecoder(d.id, {hidden: !shown}))} />
          ) : null}
          <Pressable onPress={() => onOpen(d.id)} hitSlop={8} accessibilityLabel={`${d.name} settings`}>
            <Icon name="gear" size={18} color={theme.textMuted} />
          </Pressable>
        </Pressable>
      ))}
      {error && <Text style={styles.error}>{error}</Text>}
    </View>
  );
}

function Chip({
  label,
  selected,
  onPress,
  styles,
}: {
  label: string;
  selected: boolean;
  onPress: () => void;
  styles: ReturnType<typeof makeStyles>;
}): React.JSX.Element {
  return (
    <Pressable style={[styles.chip, selected && styles.chipSelected]} onPress={onPress}>
      <Text style={[styles.chipText, selected && styles.chipTextSelected]}>{label}</Text>
    </Pressable>
  );
}

function makeStyles(theme: Theme) {
  return StyleSheet.create({
    scroll: {flex: 1, backgroundColor: theme.bg},
    center: {alignItems: 'center', justifyContent: 'center'},
    container: {padding: 20, maxWidth: 520, gap: 4},
    title: {fontSize: 20, fontWeight: '700', marginBottom: 6, color: theme.text},
    field: {marginTop: 14},
    label: {fontSize: 13, fontWeight: '600', marginBottom: 6, color: theme.textMuted},
    hint: {fontSize: 12, color: theme.textMuted},
    input: {
      borderWidth: 1,
      borderColor: theme.border,
      borderRadius: 6,
      paddingHorizontal: 10,
      paddingVertical: 8,
      fontSize: 15,
      color: theme.text,
      backgroundColor: theme.surface,
    },
    promptInput: {minHeight: 90, textAlignVertical: 'top', marginBottom: 6},
    chipRow: {flexDirection: 'row', flexWrap: 'wrap', gap: 8},
    chip: {
      paddingHorizontal: 12,
      paddingVertical: 6,
      borderRadius: 16,
      borderWidth: 1,
      borderColor: theme.border,
      backgroundColor: theme.surface,
    },
    chipSelected: {backgroundColor: theme.primary, borderColor: theme.primary},
    chipText: {fontSize: 13, color: theme.text},
    chipTextSelected: {color: theme.primaryText, fontWeight: '600'},
    rowBetween: {flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 12},
    flex: {flex: 1},
    error: {color: theme.danger, marginTop: 12},
    button: {
      backgroundColor: theme.primary,
      borderRadius: 8,
      paddingVertical: 12,
      alignItems: 'center',
      marginTop: 20,
    },
    dangerButton: {backgroundColor: theme.danger},
    buttonDisabled: {opacity: 0.5},
    buttonText: {color: theme.primaryText, fontWeight: '600'},
    smallButton: {paddingHorizontal: 12, paddingVertical: 6, borderRadius: 6, backgroundColor: theme.surfaceAlt},
    smallButtonText: {fontSize: 13, fontWeight: '600', color: theme.text},
    badge: {
      fontSize: 11,
      fontWeight: '700',
      color: theme.primaryText,
      backgroundColor: theme.primary,
      paddingHorizontal: 8,
      paddingVertical: 2,
      borderRadius: 10,
      overflow: 'hidden',
    },
    listGap: {gap: 8},
    numberRow: {flexDirection: 'row', gap: 8, marginBottom: 6},
    decoderRow: {
      flexDirection: 'row',
      alignItems: 'center',
      gap: 10,
      padding: 12,
      borderRadius: 10,
      borderWidth: 1,
      borderColor: theme.border,
      backgroundColor: theme.surface,
    },
    decoderRowDefault: {borderColor: theme.primary},
    decoderName: {fontSize: 15, fontWeight: '700', color: theme.text},
  });
}
