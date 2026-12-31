package codex

// CommandActivity classifies both app-server and historical rollout names.
// Code mode records a script as one exec. Polls belong to the existing run.
func CommandActivity(name string) (command, poll bool) {
	switch name {
	case "exec", "exec_command", "commandExecution", "shell", "local_shell":
		return true, false
	case "wait", "write_stdin":
		return false, true
	}
	return false, false
}
