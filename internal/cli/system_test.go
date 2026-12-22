package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSystemCommands(t *testing.T) {
	for _, test := range []struct {
		args  string
		want  string
		paths string
	}{
		{"export", "name: Studio", "/system"},
		{"export --json", `"name":"Studio"`, "/system"},
		{"export --revision 2", "Studio", "/system/versions/2"},
		{"versions", "revision", "/system/versions"},
		{"diff -", "digest", "/system/diff"},
		{"validate -", "digest", "/system/validate"},
		{"apply -", "digest", "/system/diff"},
		{"apply - --yes", "revision 3", "/system/diff /system/apply"},
		{"restore 1 --yes", "revision 3", "/system/diff /system/apply"},
		{"apply - --new Studio --yes", "revision 3", "/create /system/diff /system/apply"},
		{"export --package", "name: Studio", "/system/package"},
		{"export --package --json", `{"kind":"Project"}`, "/system/package"},
		{"import -", "digest", "/system/package/preview"},
		{"import - --install --yes", "revision 3", "/system/package/preview /system/package/apply"},
		{"import - --new Studio --yes", "revision 3", "/create /system/package/preview /system/package/apply"},
	} {
		t.Run(test.args, func(t *testing.T) {
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test" {
					t.Error("missing auth")
				}
				path := strings.TrimPrefix(r.URL.Path, "/api/projects/studio")
				if path == "/api/projects" {
					path = "/create"
				}
				paths = append(paths, path)
				switch path {
				case "/create":
					w.Write([]byte(`{"id":"studio"}`))
				case "/system/package":
					w.Write([]byte(`{"yaml":"name: Studio","package":{"kind":"Project"}}`))
				case "/system/package/preview":
					var payload map[string]any
					_ = json.NewDecoder(r.Body).Decode(&payload)
					if (payload["install"] == true) != strings.Contains(test.args, "--install") {
						t.Error(payload)
					}
					w.Write([]byte(`{"base":2,"plan":"digest"}`))
				case "/system/package/apply":
					var payload map[string]any
					_ = json.NewDecoder(r.Body).Decode(&payload)
					if len(payload) != 3 || payload["base"] != float64(2) || payload["plan"] != "digest" {
						t.Error(payload)
					}
					w.Write([]byte(`{"revision":3}`))
				case "/system/validate", "/system/diff":
					w.Write([]byte(`{"base":2,"plan":"digest"}`))
				case "/system/apply":
					var payload map[string]any
					_ = json.NewDecoder(r.Body).Decode(&payload)
					if strings.Contains(test.args, "--new") && payload["keep_project_name"] != true {
						t.Error("new project name not preserved")
					}
					if payload["base"] != float64(2) || payload["plan"] != "digest" {
						t.Error(payload)
					}
					if strings.HasPrefix(test.args, "restore") && payload["restore"] != float64(1) {
						t.Error(payload)
					}
					w.Write([]byte(`{"revision":3}`))
				default:
					w.Write([]byte(`{"revision":2,"yaml":"name: Studio","definition":{"name":"Studio"}}`))
				}
			}))
			defer server.Close()
			invocation, e := parseCLIInvocation(append([]string{"system"}, strings.Fields(test.args)...))
			if e != nil || invocation.mode != cliModeSystem {
				t.Fatal(e)
			}
			var out, diagnostic bytes.Buffer
			e = runSystem(AptevaConfig{APIKey: "test", ProjectID: "studio", ServerURL: server.URL, Remote: true}, invocation.args, strings.NewReader("name: Studio"), &out, &diagnostic)
			if e != nil || !strings.Contains(out.String(), test.want) || strings.Join(paths, " ") != test.paths {
				t.Fatal(e, out.String(), paths)
			}
		})
	}
}
func TestSystemBlockedPlanNeverApplies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/diff") {
			t.Error("attempted write")
		}
		w.Write([]byte(`{"base":1,"plan":"digest","problems":["missing connection"]}`))
	}))
	defer server.Close()
	var buf bytes.Buffer
	if runSystem(AptevaConfig{APIKey: "test", ProjectID: "p", ServerURL: server.URL, Remote: true}, []string{"apply", "-", "--yes"}, strings.NewReader("doc"), &buf, &buf) == nil {
		t.Fatal("missing error")
	}
}

func TestSystemProposals(t *testing.T) {
	for _, tt := range []struct{ args, path, field string }{
		{"list", "", ""}, {"show a", "/a", ""}, {"create --base 2 --reason review --document -", "", "document"},
		{"create --base 2 --reason child --parent boss --template agent --key file", "", "create"},
		{"create --base 2 --agent boss --reason revise --instructions improve", "", "agent"},
		{"rollback --restore 1 --base 3 --reason undo", "", "restore"},
		{"test a --version 1 --wait", "/a/test", "version"}, {"cancel a --version 1", "/a/cancel", "version"},
		{"reject a --version 1 --yes", "/a/reject", "version"}, {"apply a --version 2 --yes", "/a/apply", "version"},
	} {
		t.Run(tt.args, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/projects/office/system/proposals"+tt.path {
					t.Error(r.URL.Path)
				}
				if tt.field != "" {
					var data map[string]any
					if json.NewDecoder(r.Body).Decode(&data) != nil || data[tt.field] == nil {
						t.Error(data)
					}
				}
				w.Write([]byte(`{"status":"verified"}`))
			}))
			defer srv.Close()
			var out bytes.Buffer
			e := runSystem(AptevaConfig{ServerURL: srv.URL, Remote: true, APIKey: "test", ProjectID: "office"}, strings.Fields("proposals "+tt.args), strings.NewReader("doc"), &out, &out)
			if e != nil || !json.Valid(out.Bytes()) {
				t.Fatal(e, out.String())
			}
		})
	}
	for _, args := range []string{"apply a --version 1", "reject a --yes", "show ../a", "test a --version 0", "create --reason x --base 1 --agent x --document -"} {
		var out bytes.Buffer
		if e := runSystem(AptevaConfig{}, strings.Fields("proposals "+args), strings.NewReader("doc"), &out, &out); e == nil || strings.Contains(e.Error(), "API key") {
			t.Fatal(args, e)
		}
	}
}

func TestSystemEvaluationCommands(t *testing.T) {
	for _, tt := range []struct {
		cmd, path, field string
		fail             bool
	}{
		{"health", "/health", "", false},
		{"evaluate --base 3 --wait", "/evaluations", `"allow_models":false`, true},
		{"evaluate --base 3 --allow-models", "/evaluations", `"allow_models":true`, false},
		{"evaluation job", "/evaluations/job", "", false},
		{"evaluation job --cancel", "/evaluations/job/cancel", "{}", false},
		{"capture --trace tr --expected test", "/capture", `"trace_id":"tr"`, false},
		{"capture --agent-id 8 --execution run", "/capture", `"agent_id":8`, false},
		{"proposals create --base 3 --agent lead --instructions better --evaluation job --reason fix", "/proposals", `"evaluation_id":"job"`, false},
		{"capture --execution run", "", "", true}, {"capture --trace t --activity a", "", "", true}, {"evaluation ..", "", "", true}, {"evaluate", "", "", true},
	} {
		t.Run(tt.cmd, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/projects/office/system"+tt.path {
					t.Error(r.URL.Path)
				}
				if tt.field != "" {
					var body bytes.Buffer
					body.ReadFrom(r.Body)
					if !strings.Contains(body.String(), tt.field) || r.Method != "POST" {
						t.Error(body.String())
					}
				} else if r.Method != "GET" {
					t.Error(r.Method)
				}
				w.Write([]byte(`{"base":3,"scenario":{"input":{}},"warnings":["review"],"id":"job","status":"failed"}`))
			}))
			defer srv.Close()
			var out, diag bytes.Buffer
			e := runSystem(AptevaConfig{ServerURL: srv.URL, Remote: true, APIKey: "test", ProjectID: "office"}, strings.Fields(tt.cmd), strings.NewReader(""), &out, &diag)
			if (e != nil) != tt.fail {
				t.Fatal(e)
			}
			if tt.path == "/capture" && (!strings.Contains(diag.String(), "review") || strings.TrimSpace(out.String()) != `{"input":{}}`) {
				t.Fatal(out.String(), diag.String())
			}
			if tt.path != "" && out.Len() == 0 {
				t.Fatal("missing report")
			}
		})
	}
}
