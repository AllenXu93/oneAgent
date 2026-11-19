// Keep personal signing and push project settings outside source control.
module.exports = ({ config }) => {
  const team = process.env.APPLE_TEAM_ID
  const projectId = config.extra?.eas?.projectId || process.env.EAS_PROJECT_ID
  return {
    ...config,
    ...(team && { ios: { ...config.ios, appleTeamId: team } }),
    ...(projectId && { extra: { ...config.extra, eas: { ...config.extra?.eas, projectId } } }),
    plugins: [
      ...(config.plugins || []),
      ['expo-notifications', { defaultChannel: 'expo_notifications_fallback_notification_channel', enableRemoteNotifications: !!projectId }],
    ],
  }
}
