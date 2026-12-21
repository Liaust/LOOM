import {themeOptions, applyTheme} from '../../workspace-electron/renderer/themes.js';
import {explorerVisibilityMode} from '../../workspace-electron/renderer/explorer-visibility.js';
import {preferences} from '../../workspace-electron/renderer/vira-appearance.js';

// Theme code is shared; third-party assets are imported privately per device.
export const mobileThemes = themeOptions;
const bounded = (value, min, max, fallback) => typeof value === 'number' && Number.isFinite(value) ? Math.max(min, Math.min(max, value)) : fallback;
export function mobileAppearance(value = {}, legacyTheme) {
  if (!value || typeof value !== 'object') value = {};
  const theme = value.theme ?? legacyTheme;
  return {
    theme: mobileThemes.some(item => item.id === theme) ? theme : 'coffee-cream',
    fontSize: Math.round(bounded(value.fontSize, 14, 24, 17)),
    lineHeight: bounded(value.lineHeight, 1.4, 2, 1.7),
    propertiesCollapsed: value.propertiesCollapsed === true,
    visibility: explorerVisibilityMode(value.visibility).id,
    vira: preferences(value.vira && typeof value.vira === 'object' ? value.vira : {}),
  };
}

export function privateAssetURL(status, url, convert) {
  const pack = status?.pack, prefix = `loom-theme://pack/${pack?.id}/`;
  if (typeof url !== 'string' || !url.startsWith(prefix) || !Array.isArray(pack?.assets)) return null;
  const name = url.slice(prefix.length);
  if (!/^[a-f0-9]{64}\.(svg|woff2)$/.test(name) || !pack.assets.includes(name)) return null;
  try {
    const base = new URL(status.asset_base_url);
    if (base.protocol !== 'file:' || base.hostname || !base.pathname.endsWith(`/${pack.id}/`)) return null;
    const value = convert(new URL(name, base).href);
    return /^capacitor:\/\/localhost\/_capacitor_file_\/[\w%/.-]+$/.test(value) ? value : null;
  } catch { return null; }
}
export function applyMobileAppearance(value, document) {
  const prefs = mobileAppearance(value), root = document.documentElement;
  applyTheme(document, prefs.theme);
  root.style.setProperty('--font-size', `${prefs.fontSize}px`);
  root.style.setProperty('--editor-text-size', `${prefs.fontSize}px`);
  root.style.setProperty('--editor-line-height', String(prefs.lineHeight));
  root.dataset.propertiesCollapsed = String(prefs.propertiesCollapsed);
  return prefs;
}
