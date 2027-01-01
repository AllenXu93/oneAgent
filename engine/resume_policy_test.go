package engine

import "testing"

func TestCodexResumePolicy(t *testing.T) {
	for _, tc := range []struct {
		name              string
		req               Request
		sandbox, approval string
	}{
		{"adopted", Request{Resume: "native", NativePermissions: true}, "", ""},
		{"adopted workspace", Request{Resume: "native", NativePermissions: true, AdditionalDirs: []string{"/another"}}, "", ""},
		{"managed", Request{Resume: "managed"}, "workspace-write", "never"},
		{"new", Request{NativePermissions: true}, "workspace-write", "never"},
		{"fork", Request{Resume: "native", Fork: true, NativePermissions: true}, "workspace-write", "never"},
		{"interactive", Request{Resume: "native", NativePermissions: true, Interactive: true}, "workspace-write", "on-request"},
		{"explicit bypass", Request{Resume: "managed", UnsafeBypass: true}, "danger-full-access", "never"},
		{"restrictions", Request{Resume: "native", NativePermissions: true, UnsafeBypass: true, NoTools: true}, "read-only", "never"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := codexThreadParams(tc.req, false)
			if tc.sandbox == "" {
				if len(p) != 1 || p["cwd"] != tc.req.CWD {
					t.Fatal(p)
				}
			} else if p["sandbox"] != tc.sandbox || p["approvalPolicy"] != tc.approval {
				t.Fatal(p)
			}
		})
	}
}
