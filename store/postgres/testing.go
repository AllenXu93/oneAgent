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
	_, err = conn.Exec(ctx, `TRUNCATE session_flags, session_reads, live_stream_watches, live_stream_drafts, share_files, shares, schedule_runs, schedules, turn_images, turn_image_blobs, turn_result_summaries, turn_image_uploads, notification_devices, turn_completions, machines, machine_info, sessions, events, commands, workspaces, workspace_members, workspace_mappings RESTART IDENTITY`)
	return err
}
