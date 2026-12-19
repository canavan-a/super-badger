import React, {useCallback, useEffect, useMemo, useState} from 'react';
import {ActivityIndicator, Pressable, StyleSheet, Switch, Text, TextInput, View} from 'react-native';

import {AgentTool, listProviders, listTools, OpencodeProvidersResponse, saveTool, ToolField} from '../api';
import {Theme, useTheme} from '../theme';

// Settings → Tools: the agent tools super-badger offers opencode's models
// (server/station/tools.go). Each one's settings come from the server as a
// list of fields, so this knows no tool by name; the one exception is the
// shortcut that fills an endpoint/model from opencode's configured image
// models, offered for any tool with base_url and model fields.

export function ToolSettings(): React.JSX.Element {
  const theme = useTheme();
  const styles = useMemo(() => makeStyles(theme), [theme]);
  const [tools, setTools] = useState<AgentTool[] | null>(null);
  const [providers, setProviders] = useState<OpencodeProvidersResponse | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(() => {
    listTools()
      .then(res => setTools(res.tools))
      .catch(err => setError(String(err)));
  }, []);
  useEffect(() => {
    load();
    listProviders()
      .then(setProviders)
      .catch(() => setProviders(null));
  }, [load]);

  if (!tools) {
    return error ? <Text style={styles.error}>{error}</Text> : <ActivityIndicator color={theme.text} />;
  }
  return (
    <View style={styles.list}>
      <Text style={styles.intro}>
        Tools the station's model can call. Changes reach opencode within a few seconds; nothing needs a restart.
      </Text>
      {tools.map(t => (
        <ToolCard key={t.name} tool={t} providers={providers} onSaved={setTools} styles={styles} theme={theme} />
      ))}
    </View>
  );
}

function ToolCard({
  tool,
  providers,
  onSaved,
  styles,
  theme,
}: {
  tool: AgentTool;
  providers: OpencodeProvidersResponse | null;
  onSaved: (tools: AgentTool[]) => void;
  styles: Styles;
  theme: Theme;
}): React.JSX.Element {
  const [draft, setDraft] = useState<Record<string, string>>(tool.config);
  const [secrets, setSecrets] = useState<Record<string, string>>({});
  const [clear, setClear] = useState<string[]>([]);
  const [open, setOpen] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => setDraft(tool.config), [tool.config]);

  const save = async (enabled: boolean) => {
    setSaving(true);
    setError(null);
    try {
      // Secrets only when typed: one left out keeps its stored value.
      const config = {...draft};
      for (const [k, v] of Object.entries(secrets)) {
        if (v.trim()) config[k] = v;
      }
      const res = await saveTool(tool.name, {enabled, config, clear});
      setSecrets({});
      setClear([]);
      onSaved(res.tools);
    } catch (err) {
      setError(String(err));
    } finally {
      setSaving(false);
    }
  };

  const hasEndpoint = tool.fields.some(f => f.key === 'base_url') && tool.fields.some(f => f.key === 'model');
  const imageModels = hasEndpoint ? providers?.imageModels?.filter(m => m.baseURL) ?? [] : [];

  return (
    <View style={styles.card}>
      <View style={styles.rowBetween}>
        <Pressable style={styles.flex} onPress={() => setOpen(o => !o)} accessibilityLabel={`${tool.title} settings`}>
          <Text style={styles.title}>
            {tool.title} {open ? '▾' : '▸'}
          </Text>
          <Text style={styles.status}>
            {tool.offered
              ? `On: the model has ${tool.name}`
              : tool.enabled
                ? `On, but not offered: ${tool.not_ready}`
                : 'Off'}
          </Text>
        </Pressable>
        <Switch value={tool.enabled} disabled={saving} onValueChange={save} />
      </View>
      <Text style={styles.hint}>{tool.about}</Text>

      {open && (
        <View style={styles.fields}>
          {imageModels.length > 0 && (
            <View>
              <Text style={styles.label}>Use one of opencode's image models</Text>
              <View style={styles.chipRow}>
                {imageModels.map(m => (
                  <Pressable
                    key={`${m.provider_id}/${m.model_id}`}
                    style={[styles.chip, draft.base_url === m.baseURL && draft.model === m.model_id && styles.chipOn]}
                    onPress={() => setDraft(d => ({...d, base_url: m.baseURL ?? '', model: m.model_id}))}>
                    <Text style={styles.chipText}>
                      {m.name || m.model_id} ({m.provider_id})
                    </Text>
                  </Pressable>
                ))}
              </View>
            </View>
          )}
          {tool.fields.map(f => (
            <FieldInput
              key={f.key}
              field={f}
              value={f.kind === 'secret' ? secrets[f.key] ?? '' : draft[f.key] ?? ''}
              placeholder={
                f.key === 'description'
                  ? tool.default_description
                  : f.kind === 'secret' && tool.secrets_set.includes(f.key) && !clear.includes(f.key)
                    ? '•••••• (set; type to replace)'
                    : f.placeholder ?? f.default
              }
              onChange={v =>
                f.kind === 'secret'
                  ? setSecrets(s => ({...s, [f.key]: v}))
                  : setDraft(d => ({...d, [f.key]: v}))
              }
              onClear={
                f.kind === 'secret' && tool.secrets_set.includes(f.key) && !clear.includes(f.key)
                  ? () => setClear(c => [...c, f.key])
                  : undefined
              }
              styles={styles}
              theme={theme}
            />
          ))}
          {error && <Text style={styles.error}>{error}</Text>}
          <Pressable style={styles.saveButton} disabled={saving} onPress={() => save(tool.enabled)}>
            {saving ? (
              <ActivityIndicator color={theme.primaryText} />
            ) : (
              <Text style={styles.saveText}>Save</Text>
            )}
          </Pressable>
        </View>
      )}
      {!open && error && <Text style={styles.error}>{error}</Text>}
    </View>
  );
}

function FieldInput({
  field,
  value,
  placeholder,
  onChange,
  onClear,
  styles,
  theme,
}: {
  field: ToolField;
  value: string;
  placeholder?: string;
  onChange: (v: string) => void;
  onClear?: () => void;
  styles: Styles;
  theme: Theme;
}): React.JSX.Element {
  return (
    <View>
      <View style={styles.rowBetween}>
        <Text style={styles.label}>
          {field.label}
          {field.required ? ' *' : ''}
        </Text>
        {onClear && (
          <Pressable onPress={onClear} hitSlop={6}>
            <Text style={styles.link}>Remove</Text>
          </Pressable>
        )}
      </View>
      <TextInput
        style={[styles.input, field.kind === 'multiline' && styles.multiline]}
        value={value}
        onChangeText={onChange}
        placeholder={placeholder}
        placeholderTextColor={theme.textMuted}
        autoCapitalize="none"
        autoCorrect={false}
        secureTextEntry={field.kind === 'secret'}
        keyboardType={field.kind === 'number' ? 'numeric' : field.kind === 'url' ? 'url' : 'default'}
        multiline={field.kind === 'multiline'}
      />
      {field.hint ? <Text style={styles.hint}>{field.hint}</Text> : null}
    </View>
  );
}

type Styles = ReturnType<typeof makeStyles>;

function makeStyles(theme: Theme) {
  return StyleSheet.create({
    list: {gap: 12},
    intro: {fontSize: 12, color: theme.textMuted},
    card: {borderWidth: 1, borderColor: theme.border, borderRadius: 8, padding: 12, gap: 6},
    rowBetween: {flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 12},
    flex: {flex: 1},
    title: {fontSize: 15, fontWeight: '700', color: theme.text},
    status: {fontSize: 12, color: theme.textMuted, marginTop: 2},
    hint: {fontSize: 12, color: theme.textMuted},
    fields: {gap: 12, marginTop: 8},
    label: {fontSize: 13, fontWeight: '600', color: theme.text, marginBottom: 4},
    link: {fontSize: 12, color: theme.primary},
    input: {
      borderWidth: 1,
      borderColor: theme.border,
      borderRadius: 6,
      paddingHorizontal: 10,
      paddingVertical: 8,
      fontSize: 14,
      color: theme.text,
      backgroundColor: theme.surface,
    },
    multiline: {minHeight: 80, textAlignVertical: 'top'},
    chipRow: {flexDirection: 'row', flexWrap: 'wrap', gap: 8},
    chip: {
      paddingHorizontal: 10,
      paddingVertical: 5,
      borderRadius: 14,
      borderWidth: 1,
      borderColor: theme.border,
      backgroundColor: theme.surface,
    },
    chipOn: {borderColor: theme.primary},
    chipText: {fontSize: 12, color: theme.text},
    error: {color: theme.danger, fontSize: 13},
    saveButton: {backgroundColor: theme.primary, borderRadius: 8, paddingVertical: 10, alignItems: 'center'},
    saveText: {color: theme.primaryText, fontWeight: '600'},
  });
}
