// Local device builds need a development team in the generated Xcode project.
// Keep the team out of app.json so a personal team ID is not committed; pass
// APPLE_TEAM_ID when prebuilding for a device.
module.exports = ({ config }) => {
  const team = process.env.APPLE_TEAM_ID
  if (!team) return config
  return {
    ...config,
    ios: { ...config.ios, appleTeamId: team },
  }
}
