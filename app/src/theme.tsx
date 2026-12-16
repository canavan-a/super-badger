// Theming: a handful of named color palettes the user can switch between
// from Settings, rather than the app being permanently locked to the one
// light/blue look it shipped with. Layout (padding, flex, radii, gaps) stays
// in each screen's static StyleSheet — only color tokens come from here, so
// switching themes never has to touch geometry.
import React, {createContext, useContext, useEffect, useMemo, useState} from 'react';

import {settingsStore} from './settings';

export type ThemeName = 'light' | 'dark' | 'slate' | 'sepia' | 'ember' | 'hacker' | 'nebula' | 'neon' | 'forest' | 'lavender';

export interface Theme {
  name: ThemeName;
  bg: string;
  surface: string;
  surfaceAlt: string;
  border: string;
  text: string;
  textMuted: string;
  primary: string;
  primaryText: string;
  danger: string;
  dangerBg: string;
  success: string;
  bubbleUser: string;
  bubbleUserText: string;
  bubbleAssistant: string;
  bubbleAssistantText: string;
  codeBg: string;
  codeBorder: string;
  codeText: string;
  inlineCodeBg: string;
}

const light: Theme = {
  name: 'light',
  bg: '#ffffff',
  surface: '#f6f8fa',
  surfaceAlt: '#f0f0f0',
  border: '#e5e5e5',
  text: '#1b1f24',
  textMuted: '#57606a',
  primary: '#0969da',
  primaryText: '#ffffff',
  danger: '#cf222e',
  dangerBg: '#ffebe9',
  success: '#1a7f37',
  bubbleUser: '#0969da',
  bubbleUserText: '#ffffff',
  bubbleAssistant: '#f0f0f0',
  bubbleAssistantText: '#1b1f24',
  codeBg: '#f6f8fa',
  codeBorder: '#d0d7de',
  codeText: '#24292f',
  inlineCodeBg: '#e5e5e5',
};

const dark: Theme = {
  name: 'dark',
  bg: '#0d1117',
  surface: '#161b22',
  surfaceAlt: '#21262d',
  border: '#30363d',
  text: '#e6edf3',
  textMuted: '#8b949e',
  primary: '#2f81f7',
  primaryText: '#ffffff',
  danger: '#f85149',
  dangerBg: '#3d1418',
  success: '#3fb950',
  bubbleUser: '#2f81f7',
  bubbleUserText: '#ffffff',
  bubbleAssistant: '#21262d',
  bubbleAssistantText: '#e6edf3',
  codeBg: '#161b22',
  codeBorder: '#30363d',
  codeText: '#c9d1d9',
  inlineCodeBg: '#2d333b',
};

const slate: Theme = {
  name: 'slate',
  bg: '#1e2530',
  surface: '#262e3b',
  surfaceAlt: '#2f3947',
  border: '#3c4757',
  text: '#dde3ea',
  textMuted: '#93a0b3',
  primary: '#5aa9e6',
  primaryText: '#0d1117',
  danger: '#ef6a6a',
  dangerBg: '#3a2222',
  success: '#6fcf97',
  bubbleUser: '#5aa9e6',
  bubbleUserText: '#0d1117',
  bubbleAssistant: '#2f3947',
  bubbleAssistantText: '#dde3ea',
  codeBg: '#232b37',
  codeBorder: '#3c4757',
  codeText: '#cdd6e0',
  inlineCodeBg: '#39424f',
};

const sepia: Theme = {
  name: 'sepia',
  bg: '#f4ecd8',
  surface: '#ece0c6',
  surfaceAlt: '#e5d7b8',
  border: '#d8c6a0',
  text: '#3b2f1e',
  textMuted: '#7a6a4d',
  primary: '#a0651b',
  primaryText: '#fdf6e7',
  danger: '#a13c2c',
  dangerBg: '#f0dcd2',
  success: '#4e7c3a',
  bubbleUser: '#a0651b',
  bubbleUserText: '#fdf6e7',
  bubbleAssistant: '#e5d7b8',
  bubbleAssistantText: '#3b2f1e',
  codeBg: '#ece0c6',
  codeBorder: '#d8c6a0',
  codeText: '#3b2f1e',
  inlineCodeBg: '#dccca3',
};

// Same dark base as `dark`, swapping its blue accent for a warm red/orange
// one — buttons, the user's chat bubble, links, and syntax-highlight numbers
// all pick up the orange; danger stays a true red so "delete"/errors don't
// blend into the accent color.
const ember: Theme = {
  name: 'ember',
  bg: '#050403',
  surface: '#0c0908',
  surfaceAlt: '#150f0d',
  border: '#241815',
  text: '#e8d9d0',
  textMuted: '#8a6c5f',
  primary: '#8a3620',
  primaryText: '#f1e2d9',
  danger: '#c93a3a',
  dangerBg: '#1c0d0c',
  success: '#4f9e70',
  bubbleUser: '#8a3620',
  bubbleUserText: '#f1e2d9',
  bubbleAssistant: '#150f0d',
  bubbleAssistantText: '#e8d9d0',
  codeBg: '#0c0908',
  codeBorder: '#241815',
  codeText: '#d9c9bf',
  inlineCodeBg: '#1c130f',
};

// The desktop's Stylix scheme (base16 "Hardhacker", /etc/nixos/modules/desktop.nix):
// dusky purple-grey page, lilac text, purple accent, mint success.
const hacker: Theme = {
  name: 'hacker',
  bg: '#211e2a',
  surface: '#2c2737',
  surfaceAlt: '#352f43',
  border: '#3f3951',
  text: '#e4dee9',
  textMuted: '#8a829e',
  primary: '#bd93f9',
  primaryText: '#211e2a',
  danger: '#e965a5',
  dangerBg: '#3a1f30',
  success: '#b1f2a7',
  bubbleUser: '#bd93f9',
  bubbleUserText: '#211e2a',
  bubbleAssistant: '#352f43',
  bubbleAssistantText: '#e4dee9',
  codeBg: '#2c2737',
  codeBorder: '#3f3951',
  codeText: '#f2e8f0',
  inlineCodeBg: '#3f3951',
};

// Hardhacker's darker cousin: near-black violet page with its cyan as the accent.
const nebula: Theme = {
  name: 'nebula',
  bg: '#0f0d16',
  surface: '#17141f',
  surfaceAlt: '#201c2b',
  border: '#2e2840',
  text: '#e2dcef',
  textMuted: '#8079a0',
  primary: '#7fdbe0',
  primaryText: '#0f0d16',
  danger: '#ef5f7e',
  dangerBg: '#2a1220',
  success: '#9be89a',
  bubbleUser: '#7fdbe0',
  bubbleUserText: '#0f0d16',
  bubbleAssistant: '#201c2b',
  bubbleAssistantText: '#e2dcef',
  codeBg: '#17141f',
  codeBorder: '#2e2840',
  codeText: '#d6cfe6',
  inlineCodeBg: '#262036',
};

// Synthwave: deep plum page, hot-pink accent (hardhacker's base0E), mint success.
const neon: Theme = {
  name: 'neon',
  bg: '#120b1a',
  surface: '#1b1126',
  surfaceAlt: '#261833',
  border: '#3a2550',
  text: '#f3e6f7',
  textMuted: '#a487b4',
  primary: '#ff4fb4',
  primaryText: '#120b1a',
  danger: '#ff5a5a',
  dangerBg: '#2e0f16',
  success: '#5cf2c0',
  bubbleUser: '#ff4fb4',
  bubbleUserText: '#120b1a',
  bubbleAssistant: '#261833',
  bubbleAssistantText: '#f3e6f7',
  codeBg: '#1b1126',
  codeBorder: '#3a2550',
  codeText: '#ead8f0',
  inlineCodeBg: '#2e1d3d',
};

// Dark moss green with a leafy accent.
const forest: Theme = {
  name: 'forest',
  bg: '#141a16',
  surface: '#1b231e',
  surfaceAlt: '#232d27',
  border: '#334037',
  text: '#dfe8de',
  textMuted: '#8fa393',
  primary: '#8cc56f',
  primaryText: '#141a16',
  danger: '#e0675e',
  dangerBg: '#34201d',
  success: '#5fbf8a',
  bubbleUser: '#8cc56f',
  bubbleUserText: '#141a16',
  bubbleAssistant: '#232d27',
  bubbleAssistantText: '#dfe8de',
  codeBg: '#1b231e',
  codeBorder: '#334037',
  codeText: '#d2ddd1',
  inlineCodeBg: '#2a352e',
};

// A light companion to `hacker`: pale lilac page, violet accent.
const lavender: Theme = {
  name: 'lavender',
  bg: '#f7f4fb',
  surface: '#efeaf6',
  surfaceAlt: '#e6dff0',
  border: '#d9cfe6',
  text: '#2a2435',
  textMuted: '#6e6582',
  primary: '#7c4dcc',
  primaryText: '#ffffff',
  danger: '#c2334d',
  dangerBg: '#fbe3e8',
  success: '#2f8a4a',
  bubbleUser: '#7c4dcc',
  bubbleUserText: '#ffffff',
  bubbleAssistant: '#e6dff0',
  bubbleAssistantText: '#2a2435',
  codeBg: '#efeaf6',
  codeBorder: '#d9cfe6',
  codeText: '#2a2435',
  inlineCodeBg: '#e2d9ee',
};

export const THEMES: Record<ThemeName, Theme> = {
  light,
  dark,
  slate,
  sepia,
  ember,
  hacker,
  nebula,
  neon,
  forest,
  lavender,
};

export const THEME_OPTIONS: {name: ThemeName; label: string}[] = [
  {name: 'light', label: 'Light'},
  {name: 'dark', label: 'Dark'},
  {name: 'slate', label: 'Slate'},
  {name: 'sepia', label: 'Sepia'},
  {name: 'ember', label: 'Ember'},
  {name: 'hacker', label: 'Hacker'},
  {name: 'nebula', label: 'Nebula'},
  {name: 'neon', label: 'Neon'},
  {name: 'forest', label: 'Forest'},
  {name: 'lavender', label: 'Lavender'},
];

const ThemeContext = createContext<{theme: Theme; setThemeName: (n: ThemeName) => void}>({
  theme: light,
  setThemeName: () => {},
});

export function ThemeProvider({children}: {children: React.ReactNode}): React.JSX.Element {
  const [themeName, setThemeNameState] = useState<ThemeName>('light');

  useEffect(() => {
    settingsStore.load().then(s => setThemeNameState(s.themeName));
    return settingsStore.subscribe(s => setThemeNameState(s.themeName));
  }, []);

  const setThemeName = (n: ThemeName) => {
    settingsStore.save({...settingsStore.get(), themeName: n});
  };

  const value = useMemo(() => ({theme: THEMES[themeName], setThemeName}), [themeName]);

  return <ThemeContext.Provider value={value}>{children}</ThemeContext.Provider>;
}

export function useTheme(): Theme {
  return useContext(ThemeContext).theme;
}

export function useThemeSetting(): {theme: Theme; themeName: ThemeName; setThemeName: (n: ThemeName) => void} {
  const {theme, setThemeName} = useContext(ThemeContext);
  return {theme, themeName: theme.name, setThemeName};
}
