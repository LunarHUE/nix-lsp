package server

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
)

const systemdOptions = `{
	"systemd.services": {"loc": ["systemd", "services"], "type": "attribute set of (submodule)", "description": "Definition of services."},
	"systemd.services.<name>.serviceConfig": {"loc": ["systemd", "services", "<name>", "serviceConfig"], "type": "attribute set of (systemd option)", "description": "Each attribute in this set specifies an option in the [Service] section."},
	"systemd.services.<name>.unitConfig": {"loc": ["systemd", "services", "<name>", "unitConfig"], "type": "attribute set of (systemd option)", "description": "Unit options."},
	"systemd.mounts.*.mountConfig": {"loc": ["systemd", "mounts", "*", "mountConfig"], "type": "attribute set of (systemd option)", "description": "Mount options."},
	"services.a.serviceConfig.User": {"loc": ["services", "a", "serviceConfig", "User"], "type": "string", "description": "The user of a."},
	"services.a.serviceConfig.Restart": {"loc": ["services", "a", "serviceConfig", "Restart"], "type": "boolean", "description": "Whether to restart a."}
}`

func TestSystemdHover(t *testing.T) {
	s := newSlotTesterWith(t, systemdOptions)
	for i, c := range []struct{ src, want string }{
		{"{ systemd.services.a.serviceConfig = { ▮ProtectSystem = \"strict\"; }; }", "**ProtectSystem** in `[Service]`"},
		{"{ systemd.services.a.serviceConfig.Protect▮System = \"strict\"; }", "**ProtectSystem** in `[Service]`"},
		{"{ systemd.services.a.serviceConfig.\"Protect▮System\" = \"strict\"; }", "**ProtectSystem** in `[Service]`"},
		{"{ systemd.services.a.unitConfig.Start▮LimitBurst = 1; }", "**StartLimitBurst** in `[Unit]`"},
		{"{ systemd.services.a.serviceConfig.Start▮LimitBurst = 1; }", "**StartLimitBurst** in `[Service]`"},
		{"{ systemd.services.a.serviceConfig = lib.mkIf x (lib.mkMerge [ { Us▮er = \"a\"; } ]); }", "**User** in `[Service]`"},
		{"{ systemd.services.a.serviceConfig = common // { Us▮er = \"a\"; } // b; }", "**User** in `[Service]`"},
		{"{ systemd.services.a.serviceConfig = if x then { } else { Us▮er = \"a\"; }; }", "**User** in `[Service]`"},
		{"{ systemd.services.${x} = { serviceConfig = { Us▮er = \"a\"; }; }; }", "**User** in `[Service]`"},
		{"{ systemd.services = lib.mapAttrs (n: v: { serviceConfig.Us▮er = n; }) x; }", "**User** in `[Service]`"},
		{"let hard = { serviceConfig = { Us▮er = \"a\"; }; }; in hard", "**User** in `[Service]`"},
		{"let serviceConfig = { Us▮er = \"a\"; }; in serviceConfig", "**User** in `[Service]`"},
		{"{ systemd.mounts = [ { mountConfig.Ty▮pe = \"nfs\"; } ]; }", "**Type** in `[Mount]`"},
		{"{ systemd.timers.a.timerConfig.On▮Calendar = \"daily\"; }", "**OnCalendar** in `[Timer]`"},
		{"{ config, ... }: { a = config.systemd.services.a.serviceConfig.Us▮er; }", "**User** in `[Service]`"},
		// Not a setting of systemd, or an option with its own description.
		{"{ systemd.services.a.serviceConfig.Un▮heard = 1; }", "Each attribute in this set"},
		{"{ systemd.services.a.service▮Config.User = 1; }", "Each attribute in this set"},
		{"{ config, ... }: { services.a.serviceConfig.Us▮er = \"a\"; }", "The user of a."},
		{"{ systemd.services.a.serviceConfig = f { Us▮er = 1; }; }", ""},
		{"{ systemd.services.a.serviceConfig.Environment = { Us▮er = 1; }; }", "Each attribute in this set"},
		{"{ launchd.daemons.a.serviceConfig.Ni▮ce = 1; }", ""},
	} {
		at := strings.Index(c.src, cursorMark)
		src := strings.Replace(c.src, cursorMark, "", 1)
		uri := mustURI(t, filepath.Join(s.root, "hover", string(rune('a'+i))+".nix"))
		openDocument(t, s.handler, uri, src)
		hover := requestHover(t, s.handler, uri, 0, len([]rune(src[:at])))
		text := ""
		if hover != nil {
			text = hover.Contents.Value
		}
		if c.want == "" && strings.Contains(text, "` in `[") || c.want == "" && strings.Contains(text, "man/latest") || !strings.Contains(text, c.want) {
			t.Errorf("%s\ngot %q, want %q", c.src, text, c.want)
		}
		if strings.HasPrefix(c.want, "**") && (strings.Contains(text, "Each attribute") || !strings.Contains(text, "https://www.freedesktop.org/")) {
			t.Errorf("%s\ngot %q", c.src, text)
		}
	}
}

func TestSystemdNameCompletion(t *testing.T) {
	s := newSlotTesterWith(t, systemdOptions)
	for _, c := range []struct {
		src          string
		has, without string
	}{
		{"{ systemd.services.a.serviceConfig = { ▮ }; }", "ExecStart User ProtectSystem MemoryMax", "OnCalendar WantedBy MemoryLimit"},
		{"{ systemd.services.a.serviceConfig = {\n  Prot▮\n}; }", "ProtectSystem ProtectHome", "ExecStart"},
		{"{ systemd.services.a.serviceConfig.Prot▮ }", "ProtectSystem", "ExecStart"},
		{"{ systemd.services.a = {\n  serviceConfig.▮\n  wantedBy = [ ];\n}; }", "ProtectSystem", ""},
		{"{ systemd.services.a.serviceConfig = {\n  User = \"a\";\n  ▮\n  Group = \"b\";\n  Type = \"simple\";\n}; }", "ExecStart", "User Group Type"},
		{"{ systemd.services.a = { serviceConfig.User = 1; serviceConfig.▮ = 1; serviceConfig.Group = 1; }; }", "ExecStart", "User Group"},
		{"{ systemd.services.a = { serviceConfig.User = 1; serviceConfig = { ▮ }; serviceConfig.Group = 1; }; }", "ExecStart", "User Group"},
		{"{ systemd.services.a = { serviceConfig.User = 1; serviceConfig = lib.mkIf x { ▮ }; serviceConfig.Group = 1; }; }", "ExecStart", "User Group"},
		{"{ systemd.services.a.unitConfig = { ▮ }; }", "ConditionPathExists StartLimitBurst", "After Description WantedBy ExecStart"},
		{"{ systemd.services.a.serviceConfig = common // { ▮ }; }", "ExecStart", ""},
		{"{ systemd.services.a.serviceConfig = lib.mkMerge [ { a = 1; } { ▮ } ]; }", "ExecStart", ""},
		{"{ systemd.services.a.serviceConfig = if x then { ▮ } else { }; }", "ExecStart", ""},
		{"{ systemd.services.a.serviceConfig = let a = 1; in { ▮ }; }", "ExecStart", ""},
		{"{ systemd.services.${x}.serviceConfig = { ▮ }; }", "ExecStart", ""},
		{"{ systemd.services.${x} = { serviceConfig = { Ex▮ }; }; }", "ExecStart", "User"},
		{"{ systemd.services = lib.mapAttrs (n: v: { serviceConfig.▮ }) x; }", "ExecStart", ""},
		{"let hard = { serviceConfig = { ▮ }; }; in hard", "ExecStart", ""},
		{"let serviceConfig = lib.mkIf x { ▮ }; in serviceConfig", "ExecStart", ""},
		{"{ systemd.mounts = [ { mountConfig = { ▮ }; } ]; }", "What Where", "ExecStart"},
		{"{ systemd.timers.a.timerConfig = { ▮ }; }", "OnCalendar Persistent", "ExecStart"},
		{"{ systemd.sockets.a.socketConfig = { ▮ }; }", "ListenStream", "OnCalendar"},
		{"{ systemd.paths.a.pathConfig = { ▮ }; }", "PathExists", "OnCalendar"},
		{"{ systemd.slices.a.sliceConfig = { ▮ }; }", "MemoryMax", "OnCalendar"},
		{"{ systemd.automounts = [ { automountConfig.▮ } ]; }", "TimeoutIdleSec", "OnCalendar"},
		// Elsewhere.
		{"{ systemd.services.a.serviceConfig = f { ▮ }; }", "", "ExecStart"},
		{"{ systemd.services.a.serviceConfig = { Environment = { ▮ }; }; }", "", "ExecStart"},
		{"{ systemd.services.a.serviceConfig = { ExecStart = \"▮\"; }; }", "", "ExecStart"},
		{"{ systemd.services.a = { serviceConfig = { }; ▮ }; }", "", "ExecStart"},
		{"{ serviceConfig = { }; a = { ▮ }; }", "", "ExecStart"},
		{"{ a = { serviceConfig, ▮ }: 1; }", "", "ExecStart"},
		{"{ launchd.daemons.a.serviceConfig = { ▮ }; }", "", "ExecStart"},
		{"{ config, ... }: { services.a.serviceConfig = { ▮ }; }", "User Restart", "ExecStart"},
	} {
		list, applied := s.complete(t, c.src)
		var labels []string
		if list != nil {
			for _, item := range list.Items {
				labels = append(labels, item.Label)
			}
		}
		for _, name := range strings.Fields(c.has) {
			if !slices.Contains(labels, name) {
				t.Errorf("%s\nno %s in %v", c.src, name, labels)
			}
		}
		for _, name := range strings.Fields(c.without) {
			if slices.Contains(labels, name) {
				t.Errorf("%s\n%s is offered", c.src, name)
			}
		}
		if c.src == "{ systemd.services.a.serviceConfig.Prot▮ }" && applied["ProtectSystem"] != "{ systemd.services.a.serviceConfig.ProtectSystem }" {
			t.Errorf("got %q", applied["ProtectSystem"])
		}
	}
	list, _ := s.complete(t, "{ systemd.services.a.serviceConfig.ProtectSys▮ }")
	if list == nil || len(list.Items) != 1 || list.Items[0].Kind != completionItemKindField || list.Items[0].Documentation != nil {
		t.Fatalf("got %+v", list)
	}
	resolved := requestResolve(t, s.handler, list.Items[0])
	if resolved.Documentation == nil || !strings.HasPrefix(resolved.Documentation.Value, "**ProtectSystem** in `[Service]`") {
		t.Errorf("got %+v", resolved.Documentation)
	}
}

func TestSystemdValueCompletion(t *testing.T) {
	s := newSlotTesterWith(t, systemdOptions)
	for _, c := range []struct {
		src, first string
		applied    map[string]string
	}{
		{"{ systemd.services.a.serviceConfig.ProtectSystem = ▮; }", `true false "full" "strict"`,
			map[string]string{`"strict"`: `{ systemd.services.a.serviceConfig.ProtectSystem = "strict"; }`}},
		{"{ systemd.services.a.serviceConfig = {\n  ProtectSystem = ▮\n}; }", `true false "full" "strict"`, nil},
		{"{ systemd.services.a.serviceConfig.ProtectSystem = lib.mkForce ▮; }", `true false "full" "strict"`, nil},
		{"{ systemd.services.a.serviceConfig.ProtectSystem = \"▮\"; }", "full strict",
			map[string]string{"full": `{ systemd.services.a.serviceConfig.ProtectSystem = "full"; }`}},
		{"{ systemd.services.a.serviceConfig = { Restart = \"on-f▮\"; }; }", "on-failure",
			map[string]string{"on-failure": `{ systemd.services.a.serviceConfig = { Restart = "on-failure"; }; }`}},
		{"{ systemd.services.a.serviceConfig = { Restart = lib.mkDefault \"alw▮ays\"; }; }", "always", nil},
		{"let hard.serviceConfig.Restart = \"on-f▮\"; in hard", "on-failure", nil},
		{"let x = 1; in { systemd.services.a.serviceConfig.PrivateTmp = tr▮; }", "true", nil},
		// No fixed list, or no value.
		{"{ systemd.services.a.serviceConfig.User = ▮; }", "", nil},
		{"{ systemd.services.a.serviceConfig.User = \"▮\"; }", "", nil},
		{"{ systemd.services.a.serviceConfig.PrivateDevices = \"▮\"; }", "", nil},
		{"{ systemd.services.a.serviceConfig.Restart = f \"▮\"; }", "", nil},
		{"{ systemd.services.a.serviceConfig.Restart = \"${x}▮\"; }", "", nil},
		{"{ systemd.services.a.serviceConfig.Restart = [ ▮ ]; }", "", nil},
		{"{ a.Restart = \"▮\"; b.serviceConfig = { }; }", "", nil},
		// The option of the user's own module says what it takes.
		{"{ config, ... }: { services.a.serviceConfig.Restart = ▮; }", "false true", nil},
	} {
		list, applied := s.complete(t, c.src)
		var labels []string
		if list != nil {
			items := slices.Clone(list.Items)
			slices.SortStableFunc(items, func(a, b CompletionItem) int { return strings.Compare(a.SortText, b.SortText) })
			for _, item := range items {
				if item.Kind == completionItemKindValue {
					labels = append(labels, item.Label)
				}
			}
		}
		if got := strings.Join(labels, " "); got != c.first {
			t.Errorf("%s\ngot %q, want %q", c.src, got, c.first)
		}
		for label, want := range c.applied {
			if applied[label] != want {
				t.Errorf("%s\n%s gives %q", c.src, label, applied[label])
			}
		}
	}
}

func TestSystemdSettingIgnored(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	dir := t.TempDir()
	initWithDatasets(t, handler, dir, "", "")
	uri := mustURI(t, filepath.Join(dir, "a.nix"))
	openDocument(t, handler, uri, `{
  # nixls: ignore unknown-systemd-setting
  systemd.services.a.serviceConfig.ProtectKernelTunable = true;
  systemd.services.b.serviceConfig.ConditionUser = "a";
}`)
	waitForDiagnosticCode(t, handler, uri, mistakes.CodeSystemdWrongSection)
	diagnostics, _ := shown(handler, uri)
	for _, d := range diagnostics {
		if d.Code == mistakes.CodeUnknownSystemdSetting {
			t.Errorf("still there: %+v", d)
		}
	}
}
