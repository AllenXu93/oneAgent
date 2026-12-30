import { Stack } from 'expo-router'
import * as SplashScreen from 'expo-splash-screen'
import { StatusBar } from 'expo-status-bar'
import { useState } from 'react'
import { SafeAreaProvider } from 'react-native-safe-area-context'

import { CompletionNotifications } from '@/components/CompletionNotifications'
import { DisplayProvider } from '@/components/DisplayProvider'
import { LaunchScreen } from '@/components/LaunchScreen'
import { AuthProvider, useAuth } from '@/lib/auth'
import { GatewayStreamProvider } from '@/lib/gatewayStream'
import { useTheme } from '@/lib/theme'

void SplashScreen.preventAutoHideAsync().catch(() => {})

export default function RootLayout() {
  return (
    <SafeAreaProvider>
      <DisplayProvider>
        <AuthProvider>
          <GatewayStreamProvider>
            <CompletionNotifications>
              <RootNavigator />
            </CompletionNotifications>
          </GatewayStreamProvider>
        </AuthProvider>
      </DisplayProvider>
    </SafeAreaProvider>
  )
}

function RootNavigator() {
  const { c, scheme } = useTheme()
  const { ready } = useAuth()
  const [launched, setLaunched] = useState(false)

  return (
    <>
      <StatusBar style={scheme === 'dark' ? 'light' : 'dark'} />
      {ready && (
        <Stack
          screenOptions={{
            headerShown: false,
            contentStyle: { backgroundColor: c.canvas },
            animation: 'slide_from_right',
          }}
        >
          <Stack.Screen name="index" />
          <Stack.Screen name="session" getId={({ params }) => {
            if (!params?.machine || !params.engine || !params.native_id) return undefined
            return JSON.stringify([params.machine, params.engine, params.native_id, params.turn_id ?? ''])
          }} />
          <Stack.Screen name="new" />
          <Stack.Screen name="assistant" />
          <Stack.Screen name="settings" />
        </Stack>
      )}
      {!launched && <LaunchScreen onFinish={setLaunched} />}
    </>
  )
}
