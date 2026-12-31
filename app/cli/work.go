//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/pkg/daemonclient"
	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/spf13/cobra"
)

const workTimeout = time.Second

func workCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "work", Short: "manage local work records and inspect storage"}
	cmd.AddCommand(workReportCommand(opts, "report"), workReportCommand(opts, "register"), workListCommand(opts),
		workSearchCommand(opts), workStatusCommand(opts), workStorageCommand(opts), workInstructionsCommand(),
		workResolveCommand(opts, false), workResolveCommand(opts, true), workPrepareCommand(opts), workAttachCommand(opts), workCleanupCommand(opts))
	addGroupHelp(cmd)
	return cmd
}

func workReportCommand(opts *options, name string) *cobra.Command {
	var stdin, fileFallback bool
	var format string
	cmd := &cobra.Command{
		Use: name + " --stdin [--format json|lines]", Short: "record one progress update with the local daemon",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 {
				return fmt.Errorf("work %s accepts its content through standard input", name)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			report, err := decodeWorkReport(cmd.InOrStdin(), format)
			if err != nil {
				return err
			}
			req := workRequest(opts, report)
			ctx, cancel := context.WithTimeout(cmd.Context(), workTimeout)
			defer cancel()
			client, err := daemonclient.ConnectWork(daemonclient.Options{StateDir: workStateDir(opts)})
			if err != nil {
				return workConnectError(err)
			}
			defer client.Close()
			if name == "register" || fileFallback && noWorkIdentity(req) {
				item, err := client.RegisterWorkFile(ctx, store.WorkFileRequest{CWD: req.CWD, Report: report})
				if err != nil {
					return workServiceError(ctx, err)
				}
				if item.ID == "" || item.Origin != "file" {
					return errors.New("invalid local work file registration")
				}
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"state": "registered", "id": item.ID})
			}
			receipt, err := client.WorkReport(ctx, req)
			if err != nil {
				return workServiceError(ctx, err)
			}
			if receipt.State != store.WorkReceived || receipt.Receipt == "" {
				return errors.New("invalid local work receipt; check OneAgent CLI and daemon versions")
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(receipt)
		},
	}
	cmd.Flags().BoolVar(&stdin, "stdin", false, "read the work report from standard input")
	if name == "register" {
		cmd.Short = "register local files by primary path without associating a session"
	} else {
		cmd.Flags().BoolVar(&fileFallback, "file-fallback", false, "register verified local outputs only if no session identity is present")
	}
	cmd.Flags().StringVar(&format, "format", "json", "input format: json or lines")
	cmd.PreRunE = func(_ *cobra.Command, _ []string) error {
		if !stdin {
			return fmt.Errorf("work %s requires --stdin", name)
		}
		return nil
	}
	return cmd
}

func noWorkIdentity(req store.WorkRequest) bool {
	return req.Engine == "" && req.NativeID == "" && req.ManagedID == "" &&
		os.Getenv("CODEX_THREAD_ID") == "" && os.Getenv("CLAUDE_CODE_SESSION_ID") == "" &&
		os.Getenv("GEMINI_CLI") != "1" && os.Getenv(session.SessionIDEnv) == ""
}

func workListCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use: "list", Short: "list confirmed local work items", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), workTimeout)
			defer cancel()
			client, err := daemonclient.ConnectWork(daemonclient.Options{StateDir: workStateDir(opts)})
			if err != nil {
				return workConnectError(err)
			}
			defer client.Close()
			items, err := client.WorkList(ctx)
			if err != nil {
				return workServiceError(ctx, err)
			}
			out := cmd.OutOrStdout()
			if opts.json {
				if items == nil {
					items = []store.WorkItem{}
				}
				return json.NewEncoder(out).Encode(items)
			}
			if len(items) == 0 {
				_, err := fmt.Fprintln(out, "No local work items.")
				return err
			}
			for _, item := range items {
				if _, err := fmt.Fprintf(out, "%s  %s\n  %s\n", item.ID, item.Goal, item.Progress); err != nil {
					return err
				}
				if item.Next != "" {
					if _, err := fmt.Fprintf(out, "  Next: %s\n", item.Next); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}
}

var errWorkSocketPermission = errors.New("permission denied accessing the local OneAgent daemon socket")

func workSocketPermissionDenied(err error) bool {
	return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES)
}

func workConnectError(err error) error {
	if workSocketPermissionDenied(err) {
		return errWorkSocketPermission
	}
	return errors.New("local work service unavailable")
}

func workServiceError(ctx context.Context, err error) error {
	if workSocketPermissionDenied(err) {
		return errWorkSocketPermission
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return errors.New("local work service timed out")
	}
	return errors.New("local work request failed; check that OneAgent CLI and daemon versions are compatible and work reporting is enabled")
}

func workStateDir(opts *options) string {
	if opts.state != "" {
		return opts.state
	}
	return os.Getenv(session.StateDirEnv)
}

func workRequest(opts *options, report store.WorkReport) store.WorkRequest {
	req := store.WorkRequest{RequestID: rand.Text(), Report: report}
	req.CWD, _ = os.Getwd()
	codex := strings.TrimSpace(os.Getenv("CODEX_THREAD_ID"))
	claude := strings.TrimSpace(os.Getenv("CLAUDE_CODE_SESSION_ID"))
	gemini := os.Getenv("GEMINI_CLI") == "1"
	switch {
	case gemini && (codex != "" || claude != ""):
		return req
	case gemini:
		req.Engine = "gemini"
		return req
	case codex != "" && claude != "":
		return req
	case codex != "":
		req.Engine, req.NativeID = "codex", codex
	case claude != "":
		req.Engine, req.NativeID = "claude", claude
	}
	workerDir := os.Getenv(session.StateDirEnv)
	if workerDir != "" && filepath.Clean(workerDir) == filepath.Clean(workStateDir(opts)) {
		req.ManagedID = strings.TrimSpace(os.Getenv(session.SessionIDEnv))
	}
	return req
}

func decodeWorkReport(input io.Reader, format string) (store.WorkReport, error) {
	var report store.WorkReport
	if format != "json" && format != "lines" {
		return report, errors.New("work report format must be json or lines")
	}
	raw, err := io.ReadAll(io.LimitReader(input, workitem.MaxReportBytes+1))
	if err != nil {
		return report, errors.New("unable to read work report")
	}
	if len(raw) > workitem.MaxReportBytes {
		return report, errors.New("work report exceeds 4096 bytes")
	}
	if !utf8.Valid(raw) {
		return report, errors.New("work report must be UTF-8")
	}
	if format == "lines" {
		report, err = decodeWorkReportLines(raw)
	} else {
		report, err = decodeWorkReportJSON(raw)
	}
	if err != nil {
		return report, err
	}
	if err := workitem.Validate(report); err != nil {
		return report, errors.New("work report violates content limits or contains sensitive data")
	}
	return report, nil
}

func decodeWorkReportLines(raw []byte) (store.WorkReport, error) {
	var report store.WorkReport
	invalid := errors.New("invalid work report; expected one goal and progress line, optional next line, and optional output or reference lines")
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), ":")
		value = strings.Trim(value, " ")
		if !ok || value == "" {
			return report, invalid
		}
		var scalar *string
		switch key {
		case "goal":
			scalar = &report.Goal
		case "progress":
			scalar = &report.Progress
		case "next":
			scalar = &report.Next
		case "output":
			report.Outputs = append(report.Outputs, value)
		case "reference":
			report.References = append(report.References, value)
		default:
			return report, invalid
		}
		if scalar != nil {
			if *scalar != "" {
				return report, invalid
			}
			*scalar = value
		}
	}
	return report, nil
}

func decodeWorkReportJSON(raw []byte) (store.WorkReport, error) {
	var report store.WorkReport
	invalid := errors.New("invalid work report; expected one JSON object with goal, progress and optional next, outputs, references")
	dec := json.NewDecoder(bytes.NewReader(raw))
	if opening, err := dec.Token(); err != nil || opening != json.Delim('{') {
		return report, invalid
	}
	seen := make(map[string]bool, 5)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return report, invalid
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil || bytes.Equal(value, []byte("null")) {
			return report, invalid
		}
		switch key {
		case "goal":
			err = json.Unmarshal(value, &report.Goal)
		case "progress":
			err = json.Unmarshal(value, &report.Progress)
		case "next":
			err = json.Unmarshal(value, &report.Next)
		case "outputs", "references":
			var entries []*string
			if err = json.Unmarshal(value, &entries); err != nil {
				return report, invalid
			}
			dest := &report.Outputs
			if key == "references" {
				dest = &report.References
			}
			for _, entry := range entries {
				if entry == nil {
					return report, invalid
				}
				*dest = append(*dest, *entry)
			}
		default:
			return report, invalid
		}
		if err != nil {
			return report, invalid
		}
	}
	if closing, err := dec.Token(); err != nil || closing != json.Delim('}') {
		return report, invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return report, invalid
	}
	return report, nil
}
