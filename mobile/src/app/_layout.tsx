import { Stack } from 'expo-router'
import { StatusBar } from 'expo-status-bar'
import { View } from 'react-native'
import { SafeAreaProvider } from 'react-native-safe-area-context'

import { CompletionNotifications } from '@/components/CompletionNotifications'
import { DisplayProvider } from '@/components/DisplayProvider'
import { AuthProvider, useAuth } from '@/lib/auth'
import { GatewayStreamProvider } from '@/lib/gatewayStream'
import { useTheme } from '@/lib/theme'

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

  if (!ready) {
    return <View style={{ flex: 1, backgroundColor: c.canvas }} />
  }

  return (
    <>
      <StatusBar style={scheme === 'dark' ? 'light' : 'dark'} />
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
    </>
  )
}
