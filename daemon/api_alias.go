//go:build darwin || linux

package daemon

import "github.com/AllenXu93/oneAgent/pkg/daemonapi"

// The wire contract lives in daemonapi so clients can depend on it without the
// daemon implementation. These aliases keep the package's published API as it
// was; new code should use daemonapi directly.
type (
	ConversationRead          = daemonapi.ConversationRead
	ConversationFollow        = daemonapi.ConversationFollow
	ConversationUpdate        = daemonapi.ConversationUpdate
	FleetRow                  = daemonapi.FleetRow
	FleetList                 = daemonapi.FleetList
	FleetEngine               = daemonapi.FleetEngine
	FleetMachine              = daemonapi.FleetMachine
	FleetNewSession           = daemonapi.FleetNewSession
	FleetSend                 = daemonapi.FleetSend
	FleetSendResult           = daemonapi.FleetSendResult
	FleetSendReceipt          = daemonapi.FleetSendReceipt
	FleetEventKey             = daemonapi.FleetEventKey
	FleetEventTime            = daemonapi.FleetEventTime
	FleetAttach               = daemonapi.FleetAttach
	FleetWorkspace            = daemonapi.FleetWorkspace
	FleetWorkspaceDirectories = daemonapi.FleetWorkspaceDirectories
	FleetQuota                = daemonapi.FleetQuota
	FleetFeedMessage          = daemonapi.FleetFeedMessage
	FleetActionReply          = daemonapi.FleetActionReply
	ReviewAction              = daemonapi.ReviewAction
	ReviewResult              = daemonapi.ReviewResult
	WorkspaceRulesAction      = daemonapi.WorkspaceRulesAction
	SessionListen             = daemonapi.SessionListen
	SessionWatch              = daemonapi.SessionWatch
	RemoteSettings            = daemonapi.RemoteSettings
	RemoteSettingsChange      = daemonapi.RemoteSettingsChange
)

const (
	ConversationCursorBase = daemonapi.ConversationCursorBase
	FleetSourceLocal       = daemonapi.FleetSourceLocal
	FleetSourceRemote      = daemonapi.FleetSourceRemote
)
