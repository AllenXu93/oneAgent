package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ResetForTest empties the shared tables between tests.
func ResetForTest(ctx context.Context, url string) error {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `TRUNCATE notification_devices, turn_completions, machines, machine_info, sessions, events, commands, workspaces, workspace_members RESTART IDENTITY`)
	return err
}
