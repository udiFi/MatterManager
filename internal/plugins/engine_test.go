package plugins

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/platform"
)

func TestPluginCRUDAndInvoke(t *testing.T) {
	db, err := platform.Open(filepath.Join(t.TempDir(), "platform.json"))
	if err != nil {
		t.Fatal(err)
	}
	eng := New(db, logging.New(logging.NewSink(logging.LevelError), "test"))

	// The plugin command is a shell string, so quote the JSON for the local
	// shell: cmd.exe keeps double quotes, while POSIX sh needs single quotes.
	jsonEcho := `printf '%s\n' '{"ok":true,"value":7}'`
	if runtime.GOOS == "windows" {
		jsonEcho = `echo {"ok":true,"value":7}`
	}

	created, err := eng.Create(platform.Plugin{
		Name:    "Echo",
		Enabled: true,
		Command: config.Command{jsonEcho},
		Env:     map[string]string{"RM_TEST": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(created.ID, "plg_") || created.TimeoutMs != defaultTimeoutMs || created.CreatedAt == 0 {
		t.Fatalf("created = %+v", created)
	}
	if list := eng.List(); len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list = %+v", list)
	}

	ctx := context.Background()
	inv, err := eng.Invoke(ctx, created.ID, map[string]any{"hello": "world"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !inv.OK || inv.ExitCode != 0 || !strings.Contains(inv.Stdout, `"value":7`) {
		t.Fatalf("invocation = %+v", inv)
	}
	obj, ok := inv.Output.(map[string]any)
	if !ok || obj["ok"] != true || obj["value"] != int64(7) {
		t.Fatalf("parsed output = %#v", inv.Output)
	}
	stats := eng.Stats()[created.ID]
	if stats.Invocations != 1 || stats.Failures != 0 || !stats.LastOK {
		t.Fatalf("stats = %+v", stats)
	}

	// A non-zero exit code is reported as a failed invocation.
	exitPlugin, err := eng.Create(platform.Plugin{Name: "Fail", Enabled: true, Command: config.Command{"exit 3"}})
	if err != nil {
		t.Fatal(err)
	}
	failed, err := eng.Invoke(ctx, exitPlugin.ID, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if failed.OK || failed.ExitCode != 3 || failed.Error == "" {
		t.Fatalf("failed invocation = %+v", failed)
	}
	if st := eng.Stats()[exitPlugin.ID]; st.Failures != 1 || st.LastOK {
		t.Fatalf("failure stats = %+v", st)
	}
	if history := eng.History(10); len(history) != 2 || history[0].PluginID != exitPlugin.ID {
		t.Fatalf("history = %+v", history)
	}

	// Disabled plugins cannot be invoked.
	disabled, err := eng.Create(platform.Plugin{Name: "Off", Enabled: false, Command: config.Command{"echo hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Invoke(ctx, disabled.ID, nil, 0); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled error, got %v", err)
	}

	// Update, duplicate and delete.
	updated, err := eng.Update(created.ID, platform.Plugin{Name: "Echo 2", Enabled: true, Command: config.Command{"echo 1"}, TimeoutMs: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Echo 2" || updated.TimeoutMs != 2000 || updated.CreatedAt != created.CreatedAt {
		t.Fatalf("updated = %+v", updated)
	}
	if _, err := eng.Update("missing", platform.Plugin{Enabled: true, Command: config.Command{"echo"}}); err == nil {
		t.Fatal("expected unknown plugin error on update")
	}
	if _, err := eng.Update(created.ID, platform.Plugin{Enabled: true, Command: config.Command{"echo"}, Env: map[string]string{"BAD-KEY": "x"}}); err == nil {
		t.Fatal("expected env validation error")
	}
	if err := eng.Delete(created.ID); err != nil {
		t.Fatal(err)
	}
	if err := eng.Delete(created.ID); err == nil {
		t.Fatal("expected unknown plugin error on second delete")
	}
	if _, ok := eng.Get(created.ID); ok {
		t.Fatal("plugin still present after delete")
	}
}
