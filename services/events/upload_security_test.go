package main

import (
	"bytes"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	plg "github.com/pzaino/thecrowler/v2/pkg/plugin"
)

func installEventUploadSeams(t *testing.T) (rulesetDir, pluginDir string, events *[]cdb.Event) {
	t.Helper()
	oldRulesetsDir, oldPluginsDir := rulesetsUploadDir, pluginsUploadDir
	oldRegistry := PluginRegister
	oldRulesetAnnounce, oldPluginAnnounce := announceRulesetUpload, announcePluginUpload
	rulesetDir = t.TempDir()
	pluginDir = t.TempDir()
	rulesetsUploadDir = rulesetDir
	pluginsUploadDir = pluginDir
	PluginRegister = plg.NewJSPluginRegister()
	seen := []cdb.Event{}
	events = &seen
	announceRulesetUpload = func(event cdb.Event) error {
		*events = append(*events, event)
		return nil
	}
	announcePluginUpload = func(event cdb.Event) error {
		*events = append(*events, event)
		return nil
	}
	t.Cleanup(func() {
		rulesetsUploadDir, pluginsUploadDir = oldRulesetsDir, oldPluginsDir
		PluginRegister = oldRegistry
		announceRulesetUpload, announcePluginUpload = oldRulesetAnnounce, oldPluginAnnounce
	})
	return rulesetDir, pluginDir, events
}

func multipartUploadRequest(t *testing.T, path, field, filename string, content []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile(field, filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func serveUploadHandler(t *testing.T, handler http.HandlerFunc, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func validUploadRulesetBytes(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../pkg/ruleset/testdata/canonical_action.json")
	if err != nil {
		t.Fatalf("read valid ruleset fixture: %v", err)
	}
	return data
}

const validUploadPlugin = `// name: upload_probe
// description: upload test plugin
// type: event_plugin
function executePlugin(event, jsonData) { return {ok: true}; }
`

func TestUploadRulesetValidatesPersistsAtomicallyAndOmitsContent(t *testing.T) {
	dir, _, events := installEventUploadSeams(t)
	ruleset := validUploadRulesetBytes(t)
	rec := serveUploadHandler(t, uploadRulesetHandler, multipartUploadRequest(t, "/v1/upload/ruleset", "ruleset", "probe.ruleset.json", ruleset))
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid upload status = %d: %s", rec.Code, rec.Body.String())
	}
	written, err := os.ReadFile(filepath.Join(dir, "probe.ruleset.json"))
	if err != nil || !bytes.Equal(written, ruleset) {
		t.Fatalf("persisted ruleset mismatch: err=%v", err)
	}
	if len(*events) != 1 || (*events)[0].Type != "new_ruleset" {
		t.Fatalf("announcement = %+v", *events)
	}
	if _, exists := (*events)[0].Details["content"]; exists {
		t.Fatalf("ruleset event leaked full content: %+v", (*events)[0].Details)
	}

	// Duplicate destination is rejected without clobbering the original file.
	changed := append([]byte(nil), ruleset...)
	rec = serveUploadHandler(t, uploadRulesetHandler, multipartUploadRequest(t, "/v1/upload/ruleset", "ruleset", "probe.ruleset.json", changed))
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate status = %d: %s", rec.Code, rec.Body.String())
	}
	after, _ := os.ReadFile(filepath.Join(dir, "probe.ruleset.json"))
	if !bytes.Equal(after, ruleset) {
		t.Fatal("duplicate upload overwrote original ruleset")
	}
}

func TestUploadRulesetRejectsInvalidInputsAndRollsBack(t *testing.T) {
	dir, _, _ := installEventUploadSeams(t)
	valid := validUploadRulesetBytes(t)
	tests := []struct {
		name     string
		filename string
		content  []byte
		want     int
	}{
		{name: "invalid schema", filename: "invalid.json", content: []byte(`{"ruleset_name":"x","unknown":true}`), want: http.StatusBadRequest},
		{name: "bad yaml", filename: "bad.yaml", content: []byte("ruleset_name: [unclosed"), want: http.StatusBadRequest},
		{name: "wrong extension", filename: "bad.txt", content: valid, want: http.StatusUnsupportedMediaType},
		{name: "hidden filename", filename: ".hidden.json", content: valid, want: http.StatusBadRequest},
		// Go's multipart parser strips directory components; the resulting
		// bare name may be accepted, but it must never escape the upload dir.

		{name: "empty body", filename: "empty.json", content: nil, want: http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveUploadHandler(t, uploadRulesetHandler, multipartUploadRequest(t, "/v1/upload/ruleset", "ruleset", tc.filename, tc.content))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("rejected ruleset uploads wrote files: %v", entries)
	}

	// Oversize upload is rejected before parsing.
	big := bytes.Repeat([]byte("x"), int(maxRulesetUploadBytes)+64)
	rec := serveUploadHandler(t, uploadRulesetHandler, multipartUploadRequest(t, "/v1/upload/ruleset", "ruleset", "big.json", big))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize status = %d: %s", rec.Code, rec.Body.String())
	}

	// Announcement failure rolls the installed file back.
	announceRulesetUpload = func(cdb.Event) error { return fmt.Errorf("simulated event outage") }
	rec = serveUploadHandler(t, uploadRulesetHandler, multipartUploadRequest(t, "/v1/upload/ruleset", "ruleset", "rollback.json", valid))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("announce failure status = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "rollback.json")); !os.IsNotExist(err) {
		t.Fatalf("failed upload left file behind: %v", err)
	}
}

func TestUploadRulesetSymlinkSafety(t *testing.T) {
	if os.Getenv("GOOS") == "windows" {
		t.Skip("symlink test")
	}
	dir, _, _ := installEventUploadSeams(t)
	targetDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(targetDir, linkDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	rulesetsUploadDir = linkDir
	rec := serveUploadHandler(t, uploadRulesetHandler, multipartUploadRequest(t, "/v1/upload/ruleset", "ruleset", "probe.json", validUploadRulesetBytes(t)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("symlink directory status = %d: %s", rec.Code, rec.Body.String())
	}
	if entries, _ := os.ReadDir(targetDir); len(entries) != 0 {
		t.Fatalf("upload followed symlink directory: %v", entries)
	}

	// Existing destination symlink must also be rejected.
	if err := os.Remove(linkDir); err != nil {
		t.Fatal(err)
	}
	rulesetsUploadDir = dir
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.Symlink(outside, filepath.Join(dir, "probe.json")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	rec = serveUploadHandler(t, uploadRulesetHandler, multipartUploadRequest(t, "/v1/upload/ruleset", "ruleset", "probe.json", validUploadRulesetBytes(t)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("symlink target status = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Fatalf("upload wrote through destination symlink: %v", err)
	}
}

func TestUploadRulesetConcurrentCollision(t *testing.T) {
	dir, _, _ := installEventUploadSeams(t)
	valid := validUploadRulesetBytes(t)
	var wg sync.WaitGroup
	statuses := make(chan int, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := serveUploadHandler(t, uploadRulesetHandler, multipartUploadRequest(t, "/v1/upload/ruleset", "ruleset", "same.json", valid))
			statuses <- rec.Code
		}()
	}
	wg.Wait()
	close(statuses)
	created, conflicts := 0, 0
	for status := range statuses {
		switch status {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflicts++
		default:
			t.Fatalf("unexpected concurrent upload status %d", status)
		}
	}
	if created != 1 || conflicts != 7 {
		t.Fatalf("created=%d conflicts=%d, want 1/7", created, conflicts)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "same.json" {
		t.Fatalf("upload directory contains stray files: %v", entries)
	}
}

func TestUploadPluginValidationRegistrationAndRollback(t *testing.T) {
	_, dir, events := installEventUploadSeams(t)
	rec := serveUploadHandler(t, uploadPluginHandler, multipartUploadRequest(t, "/v1/upload/plugin", "plugin", "upload_probe.js", []byte(validUploadPlugin)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid plugin status = %d: %s", rec.Code, rec.Body.String())
	}
	if _, found := PluginRegister.GetPlugin("upload_probe.js"); !found {
		t.Fatal("uploaded plugin was not registered")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "upload_probe.js")); err != nil || string(data) != validUploadPlugin {
		t.Fatalf("persisted plugin mismatch: %v", err)
	}
	if len(*events) != 1 || (*events)[0].Type != "new_plugin" {
		t.Fatalf("plugin announcement = %+v", *events)
	}
	if _, exists := (*events)[0].Details["content"]; exists {
		t.Fatalf("plugin event leaked full content: %+v", (*events)[0].Details)
	}

	// Invalid JavaScript and missing metadata are rejected with no side effects.
	badInputs := []struct {
		name     string
		filename string
		content  string
		want     int
	}{
		{name: "syntax error", filename: "bad.js", content: "function (", want: http.StatusBadRequest},
		{name: "missing metadata", filename: "nameless.js", content: "var x = 1;", want: http.StatusBadRequest},
		{name: "wrong extension", filename: "bad.txt", content: validUploadPlugin, want: http.StatusUnsupportedMediaType},
	}
	for _, tc := range badInputs {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveUploadHandler(t, uploadPluginHandler, multipartUploadRequest(t, "/v1/upload/plugin", "plugin", tc.filename, []byte(tc.content)))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
	if _, err := os.Stat(filepath.Join(dir, "bad.js")); !os.IsNotExist(err) {
		t.Fatal("invalid plugin wrote file")
	}
	if _, found := PluginRegister.GetPlugin("bad.js"); found {
		t.Fatal("invalid plugin was registered")
	}

	// Oversize plugin body.
	big := bytes.Repeat([]byte(" "), int(maxPluginUploadBytes)+64)
	rec = serveUploadHandler(t, uploadPluginHandler, multipartUploadRequest(t, "/v1/upload/plugin", "plugin", "big.js", big))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize plugin status = %d: %s", rec.Code, rec.Body.String())
	}

	// Duplicate plugin collision preserves existing file and registry entry.
	rec = serveUploadHandler(t, uploadPluginHandler, multipartUploadRequest(t, "/v1/upload/plugin", "plugin", "upload_probe.js", []byte(validUploadPlugin)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate plugin status = %d: %s", rec.Code, rec.Body.String())
	}

	// Event failure rolls back both file and registry.
	announcePluginUpload = func(cdb.Event) error { return fmt.Errorf("simulated event outage") }
	secondPlugin := strings.Replace(validUploadPlugin, "upload_probe", "second_probe", 1)
	rec = serveUploadHandler(t, uploadPluginHandler, multipartUploadRequest(t, "/v1/upload/plugin", "plugin", "second.js", []byte(secondPlugin)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("plugin announce failure status = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "second.js")); !os.IsNotExist(err) {
		t.Fatal("failed plugin upload left file behind")
	}
	if _, found := PluginRegister.GetPlugin("second.js"); found {
		t.Fatal("failed plugin upload left registry entry")
	}
}

func TestUploadAgentRejectsHiddenNameAndUnsafeDirectory(t *testing.T) {
	dir, _ := installUploadTestSeams(t)
	rec := serveUpload(t, uploadTestRequest(t, ".hidden.agent.yaml", testAgentV1))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("hidden agent filename status = %d: %s", rec.Code, rec.Body.String())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("hidden filename wrote files: %v", entries)
	}
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "agents-link")
	if err := os.Symlink(target, link); err == nil {
		agentsUploadDir = link
		rec = serveUpload(t, uploadTestRequest(t, "probe.agent.yaml", testAgentV2))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("symlink agent dir status = %d: %s", rec.Code, rec.Body.String())
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("agent upload followed symlink directory: %v", entries)
		}
	}
}

func TestUploadHelperProcess(t *testing.T) {
	dir := os.Getenv("CROWLER_UPLOAD_HELPER_DIR")
	if dir == "" {
		return
	}
	source := os.Getenv("CROWLER_UPLOAD_HELPER_SOURCE")
	data, err := os.ReadFile(source)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read helper source: %v\n", err)
		os.Exit(2)
	}
	if _, err := installUploadFile(dir, "same.json", data); err != nil {
		if errors.Is(err, errUploadCollision) {
			os.Exit(17)
		}
		fmt.Fprintf(os.Stderr, "install: %v\n", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestUploadRulesetConcurrentIndependentProcesses(t *testing.T) {
	dir := t.TempDir()
	data := validUploadRulesetBytes(t)
	source := filepath.Join(t.TempDir(), "payload.json")
	if err := os.WriteFile(source, data, 0o600); err != nil {
		t.Fatal(err)
	}
	const workers = 6
	commands := make([]*exec.Cmd, workers)
	for i := range commands {
		cmd := exec.Command(os.Args[0], "-test.run=^TestUploadHelperProcess$")
		cmd.Env = append(os.Environ(),
			"CROWLER_UPLOAD_HELPER_DIR="+dir,
			"CROWLER_UPLOAD_HELPER_SOURCE="+source,
		)
		commands[i] = cmd
	}
	for i, cmd := range commands {
		if err := cmd.Start(); err != nil {
			t.Fatalf("start helper %d: %v", i, err)
		}
	}
	created, conflicts := 0, 0
	for i, cmd := range commands {
		err := cmd.Wait()
		if err == nil {
			created++
			continue
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 17 {
			conflicts++
			continue
		}
		t.Fatalf("helper %d failed: %v", i, err)
	}
	if created != 1 || conflicts != workers-1 {
		t.Fatalf("created=%d conflicts=%d, want 1/%d", created, conflicts, workers-1)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "same.json" {
		t.Fatalf("upload directory contains unexpected entries: %v", entries)
	}
	stored, err := os.ReadFile(filepath.Join(dir, "same.json"))
	if err != nil || !bytes.Equal(stored, data) {
		t.Fatalf("stored upload mismatch: err=%v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "same.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("installed mode = %o, want 600", info.Mode().Perm())
	}
}

func TestUploadFailsSafelyWhenAtomicLinkUnavailable(t *testing.T) {
	dir, _, _ := installEventUploadSeams(t)
	oldLink := linkUploadFile
	linkUploadFile = func(string, string) error { return errors.New("operation not supported") }
	t.Cleanup(func() { linkUploadFile = oldLink })

	rec := serveUploadHandler(t, uploadRulesetHandler, multipartUploadRequest(t, "/v1/upload/ruleset", "ruleset", "probe.json", validUploadRulesetBytes(t)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("unsupported link status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed atomic install left files behind: %v", entries)
	}
}
