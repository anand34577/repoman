import '@mantine/core/styles.css'
import '@mantine/notifications/styles.css'
import '@mantine/spotlight/styles.css'
import '@mantine/dropzone/styles.css'
import '@fontsource-variable/inter'
import '@fontsource-variable/jetbrains-mono'
import './app.css'

import { Badge, MantineProvider, createTheme, type CSSVariablesResolver, type MantineColorsTuple } from '@mantine/core'
import { ModalsProvider } from '@mantine/modals'
import { Notifications } from '@mantine/notifications'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { createBrowserRouter, RouterProvider } from 'react-router-dom'
import App from './App'
import { ErrorBoundary, RouteError } from './util'

// Indigo-violet brand; shade 6 passes WCAG AA for white text.
const brand: MantineColorsTuple = ['#f0efff', '#dedcff', '#bab5ff', '#938bfd', '#7267fb', '#5d50fa', '#5143f0', '#4236d6', '#382fc0', '#2c27a6']
// Slightly cool dark surfaces instead of neutral grey.
const dark: MantineColorsTuple = ['#c9ccd6', '#a7abb8', '#7d8292', '#5b6070', '#3a3f4d', '#2a2e39', '#20232c', '#181a22', '#12141a', '#0d0e13']

const theme = createTheme({
  primaryColor: 'brand',
  primaryShade: { light: 6, dark: 5 },
  colors: { brand, dark },
  defaultRadius: 'md',
  radius: { xs: '3px', sm: '6px', md: '8px', lg: '12px', xl: '20px' },
  cursorType: 'pointer',
  focusRing: 'auto',
  fontFamily: 'Inter Variable, Inter, system-ui, -apple-system, Segoe UI, Roboto, sans-serif',
  fontFamilyMonospace: 'JetBrains Mono Variable, ui-monospace, SFMono-Regular, Consolas, monospace',
  headings: { fontWeight: '600', sizes: { h2: { fontSize: '1.5rem', lineHeight: '1.3' } } },
  shadows: {
    xs: '0 1px 2px rgba(16, 18, 27, 0.05)',
    sm: '0 1px 3px rgba(16, 18, 27, 0.06), 0 1px 2px rgba(16, 18, 27, 0.04)',
    md: '0 4px 12px -2px rgba(16, 18, 27, 0.08), 0 2px 4px -2px rgba(16, 18, 27, 0.05)',
    lg: '0 12px 28px -6px rgba(16, 18, 27, 0.14), 0 4px 8px -4px rgba(16, 18, 27, 0.06)',
    xl: '0 24px 48px -12px rgba(16, 18, 27, 0.22)',
  },
  components: {
    Card: { defaultProps: { withBorder: true, radius: 'lg' } },
    Paper: { defaultProps: { radius: 'lg' } },
    Modal: { defaultProps: { radius: 'lg', centered: true, overlayProps: { backgroundOpacity: 0.45, blur: 3 }, closeButtonProps: { 'aria-label': 'Close' } } },
    Drawer: { defaultProps: { overlayProps: { backgroundOpacity: 0.35, blur: 2 }, closeButtonProps: { 'aria-label': 'Close' } } },
    Tooltip: { defaultProps: { withArrow: true, openDelay: 250 } },
    Menu: { defaultProps: { shadow: 'lg', radius: 'md' } },
    // sentence case everywhere: versions, repository and event names are case-sensitive
    Badge: Badge.extend({ defaultProps: { radius: 'sm' }, styles: { root: { textTransform: 'none', fontWeight: 500, letterSpacing: 0 } }, vars: (_, p) => ({ root: p.size === 'lg' || p.size === 'xl' ? {} : { '--badge-fz': '12px' } }) }),
    // a small box with the default radius turns into a circle and reads as a radio button
    Checkbox: { defaultProps: { radius: 4 } },
    Notification: { defaultProps: { radius: 'md', withBorder: true } },
    Table: { defaultProps: { verticalSpacing: 'sm' } },
  },
})

// Text on tinted surfaces (light badges, buttons, alerts) and secondary text, dark enough for WCAG AA (4.5:1).
const tintText: Record<string, [light: string, dark: string]> = {
  brand: ['#4236d6', '#bab5ff'], indigo: ['#364fc7', '#bac8ff'], blue: ['#1864ab', '#a5d8ff'], cyan: ['#0b6375', '#99e9f2'], teal: ['#066649', '#96f2d7'],
  green: ['#226b30', '#b2f2bb'], yellow: ['#7d4e00', '#ffec99'], orange: ['#a33505', '#ffd8a8'], red: ['#b42323', '#ffc9c9'], pink: ['#a61e4d', '#fcc2d7'],
  grape: ['#862e9c', '#eebefa'], gray: ['#495057', '#c9ccd6'],
}
const tints = (i: 0 | 1) => Object.fromEntries(Object.entries(tintText).map(([name, v]) => [`--mantine-color-${name}-light-color`, v[i]]))
const cssVariablesResolver: CSSVariablesResolver = () => ({
  // white text on Mantine's own red is only 3.3:1
  variables: { '--mantine-color-red-filled': '#c92a2a', '--mantine-color-red-filled-hover': '#b02525' },
  light: { ...tints(0), '--mantine-color-error': '#c92a2a', '--mantine-color-dimmed': '#5b6372', '--mantine-color-placeholder': '#727a88', '--mantine-color-default-border': '#e3e5ea', '--mantine-color-text': '#14161d' },
  dark: { ...tints(1), '--mantine-color-error': '#ff9c9c', '--mantine-color-dimmed': '#9ba0af', '--mantine-color-placeholder': '#858a9a', '--mantine-color-default-border': '#2c303b', '--mantine-color-anchor': '#a39cff', '--mantine-color-text': '#e4e6ec' },
})

// One catch-all route: pages are matched by <Routes> inside App. The data router is what lets a page
// hold back navigation while it has unsaved changes (useUnsavedGuard).
const router = createBrowserRouter([{ path: '*', element: <App />, errorElement: <RouteError /> }])

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <MantineProvider theme={theme} cssVariablesResolver={cssVariablesResolver} defaultColorScheme="auto">
      <ModalsProvider>
        <Notifications position="top-right" limit={4} />
        <ErrorBoundary>
          <RouterProvider router={router} />
        </ErrorBoundary>
      </ModalsProvider>
    </MantineProvider>
  </StrictMode>,
)
