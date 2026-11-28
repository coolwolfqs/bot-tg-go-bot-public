import { webDarkTheme, webLightTheme } from '@fluentui/tokens'

// This is intentionally the single theme writer for the console.  Fluent's
// Vue support is token based: Element Plus and local components consume the
// same CSS custom properties that Fluent components would receive from a
// FluentProvider in a React application.
const themes = {
  light: webLightTheme,
  dark: webDarkTheme,
}

export function applyFluentTheme(mode) {
  const resolvedMode = mode === 'dark' ? 'dark' : 'light'
  const root = document.documentElement
  const theme = themes[resolvedMode]

  for (const [token, value] of Object.entries(theme)) {
    root.style.setProperty(`--${token}`, String(value))
  }

  root.dataset.theme = resolvedMode
  document.body.dataset.theme = resolvedMode
  return resolvedMode
}
