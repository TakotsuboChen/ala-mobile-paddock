import { QueryClientProvider } from '@tanstack/react-query'
import { createRouter, RouterProvider } from '@tanstack/react-router'
import { StrictMode } from 'react'
import ReactDOM from 'react-dom/client'

import { DirectionProvider } from './context/direction-provider'
import { FontProvider } from './context/font-provider'
import { ThemeCustomizationProvider } from './context/theme-customization-provider'
import { ThemeProvider } from './context/theme-provider'
import './i18n/config'
import {
  clearAuthenticatedClientState,
  refreshAuthentication,
} from './lib/auth-session'
import { subscribeAuthSessionEvents } from './lib/auth-session-sync'
import { createAppQueryClient } from './lib/query-client'
import { routeTree } from './routeTree.gen'
import { useAuthStore } from './stores/auth-store'
import './styles/index.css'

const queryClient = createAppQueryClient()

const router = createRouter({
  routeTree,
  context: { queryClient },
  defaultPreload: 'intent',
  defaultPreloadStaleTime: 0,
})

declare module '@tanstack/react-router' {
  interface Register {
    router: typeof router
  }
}

subscribeAuthSessionEvents((event) => {
  if (event.kind === 'signed_out') {
    clearAuthenticatedClientState(queryClient, 'anonymous')
    if (
      typeof window !== 'undefined' &&
      !['/', '/sign-in'].includes(window.location.pathname)
    ) {
      void router.navigate({ to: '/sign-in' })
    }
    return
  }
  const currentSID = useAuthStore.getState().auth.session?.sid
  if (event.sid && event.sid === currentSID) return
  void refreshAuthentication().then((outcome) => {
    if (outcome.kind === 'authenticated') {
      void queryClient.invalidateQueries()
    }
  })
})

const rootElement = document.getElementById('root')!
if (!rootElement.innerHTML) {
  const root = ReactDOM.createRoot(rootElement)
  root.render(
    <StrictMode>
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <ThemeCustomizationProvider>
            <FontProvider>
              <DirectionProvider>
                <RouterProvider router={router} />
              </DirectionProvider>
            </FontProvider>
          </ThemeCustomizationProvider>
        </ThemeProvider>
      </QueryClientProvider>
    </StrictMode>
  )
}
