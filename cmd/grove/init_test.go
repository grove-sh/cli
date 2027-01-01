package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/grove-sh/cli/internal/config"
	"github.com/grove-sh/cli/internal/identity"
)

func writeApp(t *testing.T, dir, manifest string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

func generated(t *testing.T, repo string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(repo, config.FileName))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// What init writes has to load, or it is worse than nothing.
func TestInitWritesLoadableConfig(t *testing.T) {
	repo := tempRepo(t, "app1")
	if err := os.Remove(filepath.Join(repo, config.FileName)); err != nil {
		t.Fatal(err)
	}
	writeApp(t, filepath.Join(repo, "apps", "web"), `{"scripts":{"dev":"next dev"},"dependencies":{"next":"15"}}`)
	t.Chdir(repo)

	code, stdout, stderr := exercise(t, "init")
	if code != 0 {
		t.Fatalf("exit = %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "apps/web") {
		t.Errorf("output does not say what it found:\n%s", stdout)
	}
	// The derived name is reported, not written into the file: a fork tree
	// shares one grove.toml, and a per-clone comment would conflict on every
	// merge from upstream.
	if !strings.Contains(stdout, "the name app1") {
		t.Errorf("output does not report the derived name:\n%s", stdout)
	}
	if strings.Contains(generated(t, repo), `name = "app1"`) {
		t.Error("the derived name was written into the file")
	}

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatalf("what init wrote does not load: %v\n%s", err, generated(t, repo))
	}
	route, ok := cfg.Routes["web"]
	if !ok {
		t.Fatalf("no route for the app: %v", cfg.Routes)
	}
	if route.Dir != filepath.Join("apps", "web") {
		t.Errorf("dir = %q", route.Dir)
	}
	// One app, so it takes the context's own hostname rather than a suffix.
	if route.Label != "" {
		t.Errorf("label = %q, want the bare hostname", route.Label)
	}
	// The URL goes in [env], not on the route: a build binds nothing, and a
	// route's own variables apply only while that route is bound.
	if got := cfg.Env["NEXT_PUBLIC_SITE_URL"]; got != "{web.url}" {
		t.Errorf("[env] NEXT_PUBLIC_SITE_URL = %q", got)
	}
	if route.Env["NEXT_PUBLIC_SITE_URL"] != "" {
		t.Errorf("the URL stayed on the route, where a build cannot see it: %v", route.Env)
	}
	if route.Env["PORT"] == "" {
		t.Errorf("the port left the route, where it belongs: %v", route.Env)
	}
}

func TestInitWritesFromTheRootWhateverDirectoryYouAreIn(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	deep := filepath.Join(repo, "apps", "web", "src")
	writeApp(t, filepath.Join(repo, "apps", "web"), `{"scripts":{"dev":"vite dev"},"devDependencies":{"vite":"6"}}`)
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(deep)

	if code, _, stderr := exercise(t, "init"); code != 0 {
		t.Fatalf("exit = %d: %s", code, stderr)
	}

	if _, err := os.Stat(filepath.Join(repo, config.FileName)); err != nil {
		t.Errorf("not written at the worktree root: %v", err)
	}
	if body := generated(t, repo); !strings.Contains(body, "VITE_SITE_URL") {
		t.Errorf("did not read the framework from package.json:\n%s", body)
	}
}

func TestInitKeepsTwoAppsApart(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeApp(t, filepath.Join(repo, "apps", "web"), `{"scripts":{"dev":"next dev"},"dependencies":{"next":"15"}}`)
	writeApp(t, filepath.Join(repo, "apps", "admin"), `{"scripts":{"dev":"vite dev"},"devDependencies":{"vite":"6"}}`)
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Routes) != 2 {
		t.Fatalf("routes = %v", cfg.Routes)
	}
	// With two apps neither can take the bare hostname, so each keeps its name.
	for name, route := range cfg.Routes {
		if route.Label != name {
			t.Errorf("route %q has label %q", name, route.Label)
		}
	}
}

// The enabled flags are not a signal for whether a port gets published: kong
// binds its port with "[api] enabled = false", which is how two worktrees
// collided on 54321. So every port the stack can publish gets an allocation,
// because a spare one costs a number and a missing one costs a collision.
func TestInitAllocatesEverySupabasePort(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeStack(t, filepath.Join(repo, "packages", "db", "supabase"), disabledStack)
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatalf("what init wrote does not load: %v\n%s", err, generated(t, repo))
	}
	allocated := map[string]bool{}
	for _, entry := range cfg.All() {
		allocated[entry.Name] = true
	}
	for _, name := range []string{"api", "studio", "mail", "db", "shadow", "pooler", "analytics"} {
		if !allocated[name] {
			t.Errorf("nothing allocated for %q, though supabase may publish its port either way", name)
		}
	}
	if cfg.Env["SUPABASE_PROJECT_ID"] == "" {
		t.Error("nothing varies project_id, so two worktrees would collide on container names")
	}
	// The database URL has to name the port grove allocated, not the one the
	// stack's config pins.
	if url := cfg.Env["POSTGRES_URL"]; !strings.Contains(url, "{db.port}") {
		t.Errorf("POSTGRES_URL = %q", url)
	}
	// Every one of them outlives the command that starts the stack.
	for _, entry := range cfg.All() {
		if !entry.Detached {
			t.Errorf("%s is attached, but supabase start exits and leaves it running", entry.Ref())
		}
	}
}

// A hostname is worth minting only for something that will answer on it. The
// port is still allocated, since that is what keeps two worktrees apart.
func TestInitGivesNoHostnameToADisabledService(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeStack(t, filepath.Join(repo, "packages", "db", "supabase"), disabledStack)
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatalf("what init wrote does not load: %v\n%s", err, generated(t, repo))
	}
	for _, name := range []string{"api", "mail"} {
		if _, ok := cfg.Routes[name]; ok {
			t.Errorf("%q got a hostname, though the stack has it turned off", name)
		}
		if _, ok := cfg.Ports[name]; !ok {
			t.Errorf("%q lost its allocation along with its hostname", name)
		}
	}
	// This one the config says nothing about, so it keeps its hostname.
	if _, ok := cfg.Routes["studio"]; !ok {
		t.Error("studio lost its hostname, though nothing turned it off")
	}
}

// disabledJSONStack is disabledStack as "supabase init" lays it out since 3.4.
// The URLs sit ahead of the flags, so taking one for a comment loses them.
const disabledJSONStack = `{
  // https://supabase.com/docs/guides/local-development/cli/config
  "$schema": "https://supabase.com/schemas/config/v1.json",
  "project_id": "whatever",
  "studio": { "enabled": true, "api_url": "http://127.0.0.1", },
  /* "api": { "enabled": true }, */
  "api": {
    "enabled": false, // kong publishes its port anyway
  },
  "auth": { "enabled": false },
  "storage": { "enabled": false },
  "realtime": { "enabled": false },
  "edge_runtime": { "enabled": false },
  "local_smtp": {
    "enabled": false,
  },
  "db": { "seed": { "sql_paths": ["./seeds/*.sql",], }, },
}
`

func TestInitReadsAStackFromEitherJSONName(t *testing.T) {
	for _, name := range []string{"config.json", "config.jsonc"} {
		t.Run(name, func(t *testing.T) {
			repo := tempRepo(t, "app1")
			os.Remove(filepath.Join(repo, config.FileName))
			writeStackFile(t, filepath.Join(repo, "packages", "db", "supabase"), name, disabledJSONStack)
			t.Chdir(repo)

			_, stdout, _ := exercise(t, "init")

			if want := "a supabase stack in " + filepath.Join("packages", "db", "supabase") + ","; !strings.Contains(stdout, want) {
				t.Errorf("output does not say %q:\n%s", want, stdout)
			}
			cfg, err := config.Load(repo)
			if err != nil {
				t.Fatalf("what init wrote does not load: %v\n%s", err, generated(t, repo))
			}
			for _, service := range []string{"api", "mail"} {
				if cfg.Routes[service] != nil || cfg.Ports[service] == nil {
					t.Errorf("%q is not a bare port, though the stack has it turned off", service)
				}
			}
			if cfg.Routes["studio"] == nil {
				t.Error("studio lost its hostname, though the stack has it on")
			}
		})
	}
}

// Each file turns off a different service, so what was demoted names the file
// that was read.
func TestInitPrefersTheStackFileSupabaseReads(t *testing.T) {
	const mailOff, studioOff = `{"local_smtp": {"enabled": false}}`, `{"studio": {"enabled": false}}`
	for _, test := range []struct {
		name  string
		files map[string]string
	}{
		{"json over toml", map[string]string{"config.json": mailOff, "config.toml": "[studio]\nenabled = false\n"}},
		{"jsonc over toml", map[string]string{"config.jsonc": mailOff, "config.toml": "[studio]\nenabled = false\n"}},
		{"jsonc over json", map[string]string{"config.jsonc": mailOff, "config.json": studioOff}},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := tempRepo(t, "app1")
			os.Remove(filepath.Join(repo, config.FileName))
			for name, body := range test.files {
				writeStackFile(t, filepath.Join(repo, "supabase"), name, body)
			}
			t.Chdir(repo)

			exercise(t, "init")

			cfg, err := config.Load(repo)
			if err != nil {
				t.Fatalf("what init wrote does not load: %v\n%s", err, generated(t, repo))
			}
			if cfg.Ports["mail"] == nil {
				t.Error("mail kept its hostname, so the preferred file was not read")
			}
			if cfg.Routes["studio"] == nil {
				t.Error("studio lost its hostname to the file supabase ignores")
			}
		})
	}
}

// "[api] enabled = false" turns off the data API alone, and an app signing in
// or uploading still needs the hostname the rest is served on.
func TestInitKeepsTheAPIHostnameWhileAnythingIsServedOnIt(t *testing.T) {
	behind := []string{"api", "auth", "storage", "realtime", "edge_runtime"}
	for _, file := range []string{"config.toml", "config.jsonc"} {
		for _, on := range behind {
			// Unset is on, which is supabase's default for all of these.
			for _, enabled := range []string{"true", `"env(ENABLED)"`, ""} {
				t.Run(file+" "+on+"="+enabled, func(t *testing.T) {
					repo := tempRepo(t, "app1")
					os.Remove(filepath.Join(repo, config.FileName))
					writeApp(t, filepath.Join(repo, "apps", "web"), `{"dependencies":{"next":"15"}}`)
					body := map[string]string{"config.toml": "[studio]\nenabled = false\n", "config.jsonc": `{"studio": {"enabled": false},`}[file]
					for _, name := range behind {
						value := "false"
						if name == on {
							value = enabled
						}
						switch {
						case value == "":
						case file == "config.toml":
							body += "[" + name + "]\nenabled = " + value + "\n"
						default:
							body += `"` + name + `": {"enabled": ` + value + `},`
						}
					}
					if file == "config.jsonc" {
						body += "}"
					}
					writeStackFile(t, filepath.Join(repo, "supabase"), file, body)
					t.Chdir(repo)

					exercise(t, "init")

					cfg, err := config.Load(repo)
					if err != nil {
						t.Fatalf("what init wrote does not load: %v\n%s", err, generated(t, repo))
					}
					if cfg.Routes["api"] == nil {
						t.Errorf("api lost its hostname, though %s is served on it", on)
					}
					if got := cfg.Env["NEXT_PUBLIC_SUPABASE_URL"]; got != "{api.url}" {
						t.Errorf("NEXT_PUBLIC_SUPABASE_URL = %q", got)
					}
					if cfg.Ports["studio"] == nil {
						t.Error("studio kept its hostname, so the rest of the config was not read")
					}
				})
			}
		}
	}
}

func TestPlainJSON(t *testing.T) {
	for _, test := range []struct{ name, in, want string }{
		{"line comment", "[1, // one\n2]", `[1,2]`},
		{"line comment at the end of the file", "[1] // one", `[1]`},
		{"line comment ended by a bare carriage return", "[1, // one\r2]", `[1,2]`},
		{"block comment", "[1, /* one\n */ 2]", `[1,2]`},
		{"block comment that opens like it closes", "[1, /*/ one */ 2]", `[1,2]`},
		{"trailing commas", `{"a": [1, 2,], }`, `{"a":[1,2]}`},
		{"trailing comma behind comments", "[1, // one\n /* two */ ]", `[1]`},
		{"comma behind a comment", "[1 /* one */, 2]", `[1,2]`},
		{"comment markers in strings", `["http://a", "/* b */"]`, `["http://a","/* b */"]`},
		{"trailing comma in a string", `["a,]", ",}"]`, `["a,]",",}"]`},
		{"escaped quotes", `["\"// a", "\\", 1,]`, `["\"// a","\\",1]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got, want any
			if err := json.Unmarshal(plainJSON([]byte(test.in)), &got); err != nil {
				t.Fatalf("%s does not decode: %v", test.in, err)
			}
			if err := json.Unmarshal([]byte(test.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s decoded to %v, want %v", test.in, got, want)
			}
		})
	}

	for _, broken := range []string{`[1 2]`, `["a`, `["a\`, `[1 /* one`, `[1] /`} {
		if err := json.Unmarshal(plainJSON([]byte(broken)), new(any)); err == nil {
			t.Errorf("%s decoded, though it is not JSON", broken)
		}
	}
}

// The supabase URL names the api route, so a disabled api has to leave it
// unset: naming a route that was never written would not load.
func TestInitNamesNoSupabaseURLForADisabledAPI(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeApp(t, filepath.Join(repo, "apps", "web"), `{"scripts":{"dev":"next dev"},"dependencies":{"next":"15"}}`)
	writeStack(t, filepath.Join(repo, "packages", "db", "supabase"), disabledStack)
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatalf("what init wrote does not load: %v\n%s", err, generated(t, repo))
	}
	if got := cfg.Env["NEXT_PUBLIC_SUPABASE_URL"]; got != "" {
		t.Errorf("NEXT_PUBLIC_SUPABASE_URL = %q, but the api has no hostname", got)
	}
	if got := cfg.Env["NEXT_PUBLIC_SITE_URL"]; got != "{web.url}" {
		t.Errorf("the app lost its own URL with it: %q", got)
	}
}

// A detached entry's env block applies whatever the caller is running, which
// reads as scoped and is not. So the stack's port variables are written into
// [env], where being always set is what the section means, and the entries are
// left declaring a port and nothing else.
func TestInitPutsDetachedPortsInEnv(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeStack(t, filepath.Join(repo, "supabase"), "project_id = \"x\"\n")
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}

	// Named per entry rather than self-referential, since [env] has no self.
	for name, want := range map[string]string{
		"SUPABASE_LOCAL_SMTP_PORT": "{mail.port}",
		"SUPABASE_DB_PORT":         "{db.port}",
		"SUPABASE_API_PORT":        "{api.port}",
	} {
		if got := cfg.Env[name]; got != want {
			t.Errorf("[env] %s = %q, want %q", name, got, want)
		}
	}

	// And nothing was left behind on the entries to be misread as scoped.
	for _, entry := range cfg.All() {
		if entry.Detached && len(entry.Env) > 0 {
			t.Errorf("%s carries env that applies everywhere: %v", entry.Ref(), entry.Env)
		}
	}

	// The spelling supabase dropped is gone rather than emitted alongside.
	if _, still := cfg.Env["SUPABASE_INBUCKET_PORT"]; still {
		t.Error("[env] still sets the renamed inbucket variable")
	}
}

// A route's env applies only while that route is bound, so its own port is the
// one variable that belongs on the entry rather than above it.
func TestInitLeavesARoutesOwnPortOnTheRoute(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	if err := os.WriteFile(filepath.Join(repo, "package.json"),
		[]byte(`{"name":"web","dependencies":{"next":"15"},"scripts":{"dev":"next dev"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	web := cfg.Routes["web"]
	if web == nil {
		t.Fatalf("no web route: %v", cfg.Routes)
	}
	if got := web.Env["PORT"]; got != "{port}" {
		t.Errorf("route PORT = %q, want the self-reference {port}", got)
	}
	if _, hoisted := cfg.Env["PORT"]; hoisted {
		t.Error("[env] sets PORT, which would hand every command the web server's port")
	}
}

func TestInitRefusesToClobber(t *testing.T) {
	repo := tempRepo(t, "app1")
	t.Chdir(repo)

	code, _, stderr := exercise(t, "init")

	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr, "--force") {
		t.Errorf("stderr does not name the way past it: %q", stderr)
	}
}

// A library's dev script is a watching compiler, not a server. Judging by the
// presence of a dev script gave every package in a monorepo a hostname.
func TestInitIgnoresLibraries(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeApp(t, filepath.Join(repo, "apps", "nextjs"), `{"scripts":{"dev":"next dev"},"dependencies":{"next":"15"}}`)
	for _, library := range []string{"common", "db", "ui", "validators"} {
		writeApp(t, filepath.Join(repo, "packages", library), `{"scripts":{"dev":"tsc"},"devDependencies":{"typescript":"5"}}`)
	}
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Routes) != 1 {
		t.Fatalf("routes = %v, want only the app", cfg.Routes)
	}
	route, ok := cfg.Routes["nextjs"]
	if !ok {
		t.Fatalf("routes = %v", cfg.Routes)
	}
	// The only app, so it takes the context's own hostname.
	if route.Label != "" {
		t.Errorf("label = %q, want the bare hostname", route.Label)
	}
}

// A dependency whose name merely contains a framework's is not that framework.
func TestInitDoesNotMatchAFrameworkBySubstring(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeApp(t, filepath.Join(repo, "apps", "thing"),
		`{"scripts":{"dev":"node build.js"},"devDependencies":{"@repo/next-config":"*","vitest":"2"}}`)
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Routes) != 0 {
		t.Errorf("routes = %v, want none: next-config is not next and vitest is not vite", cfg.Routes)
	}
}

// Something under apps/ with a dev script that grove cannot identify is worth
// saying out loud, rather than silently omitting or silently guessing.
func TestInitReportsAnAppItCannotIdentify(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeApp(t, filepath.Join(repo, "apps", "worker"), `{"scripts":{"dev":"node worker.js"}}`)
	t.Chdir(repo)

	code, stdout, stderr := exercise(t, "init")
	if code != 0 {
		t.Fatalf("exit = %d: %s", code, stderr)
	}

	if !strings.Contains(stdout, "could not identify") {
		t.Errorf("output does not mention it:\n%s", stdout)
	}
	body := generated(t, repo)
	if !strings.Contains(body, "# [routes.worker]") {
		t.Errorf("no commented route to start from:\n%s", body)
	}
	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Routes) != 0 {
		t.Errorf("routes = %v, want the guess left to the reader", cfg.Routes)
	}
}

// Two apps naming the same URL variable cannot both claim it in [env], so it
// stays on each route, where it applies only while that route is bound.
func TestInitLeavesASharedURLVariableOnItsRoutes(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	for _, name := range []string{"one", "two"} {
		writeApp(t, filepath.Join(repo, "apps", name),
			`{"scripts":{"dev":"astro dev"},"devDependencies":{"astro":"5"}}`)
	}
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatalf("what init wrote does not load: %v\n%s", err, generated(t, repo))
	}
	if cfg.Env["PUBLIC_SITE_URL"] != "" {
		t.Errorf("[env] claims a variable two apps disagree about: %q", cfg.Env["PUBLIC_SITE_URL"])
	}
	for _, name := range []string{"one", "two"} {
		if cfg.Routes[name].Env["PUBLIC_SITE_URL"] == "" {
			t.Errorf("route %q lost its URL: %v", name, cfg.Routes[name].Env)
		}
	}
}

// Every app in a project talks to the same stack, so the API's URL is worth
// setting for them, under whatever prefix each framework exposes.
func TestInitNamesTheSupabaseAPIForTheApp(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeApp(t, filepath.Join(repo, "apps", "web"), `{"scripts":{"dev":"next dev"},"dependencies":{"next":"15"}}`)
	writeStack(t, filepath.Join(repo, "packages", "db", "supabase"), "project_id = \"x\"\n")
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatalf("what init wrote does not load: %v\n%s", err, generated(t, repo))
	}
	if got := cfg.Env["NEXT_PUBLIC_SUPABASE_URL"]; got != "{api.url}" {
		t.Errorf("NEXT_PUBLIC_SUPABASE_URL = %q", got)
	}
	// Both names come from one prefix, so they cannot drift apart.
	if got := cfg.Env["NEXT_PUBLIC_SITE_URL"]; got != "{web.url}" {
		t.Errorf("NEXT_PUBLIC_SITE_URL = %q", got)
	}
}

// Without a stack there is no API to name, so nothing is set.
func TestInitNamesNoSupabaseURLWithoutAStack(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeApp(t, filepath.Join(repo, "apps", "web"), `{"scripts":{"dev":"vite dev"},"devDependencies":{"vite":"6"}}`)
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Env["VITE_SUPABASE_URL"]; got != "" {
		t.Errorf("VITE_SUPABASE_URL = %q, but there is no stack", got)
	}
}

// disabledStack is the shape that started all this: kong publishes 54321 with
// the api turned off, and nothing at all answers for mail.
const disabledStack = `
project_id = "whatever"

[api]
enabled = false

[auth]
enabled = false

[realtime]
enabled = false

[edge_runtime]
enabled = false

[local_smtp]
enabled = false

[storage]
enabled = false

[storage.buckets.app]
public = false
`

func writeStack(t *testing.T, dir, body string) {
	t.Helper()
	writeStackFile(t, dir, "config.toml", body)
}

func writeStackFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// exported reads shell-format env output back into a map.
func exported(stdout string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(stdout, "\n") {
		name, value, found := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if found {
			out[name] = strings.Trim(value, "'")
		}
	}
	return out
}

// The comment above a route is the only place its hostname appears before
// anything runs, so it has to be the hostname the route will really answer on.
// One pointing somewhere nothing serves is worse than no comment at all.
func TestInitCommentsEachRouteWithItsHostname(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeApp(t, filepath.Join(repo, "apps", "web"), `{"scripts":{"dev":"next dev"},"dependencies":{"next":"15"}}`)
	writeStack(t, filepath.Join(repo, "supabase"), "project_id = \"x\"\n")
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatalf("what init wrote does not load: %v\n%s", err, generated(t, repo))
	}
	lines := strings.Split(generated(t, repo), "\n")
	// The one app takes the bare hostname and the stack's services take a
	// suffix, so both shapes are covered here.
	for name, route := range cfg.Routes {
		header := "[routes." + name + "]"
		at := slices.Index(lines, header)
		if at < 1 {
			t.Errorf("no %s in what init wrote:\n%s", header, generated(t, repo))
			continue
		}
		want := "# https://" + identity.ComposeLabel("<context>", route.Label) + "." + defaultDomain
		if lines[at-1] != want {
			t.Errorf("above %s: %q, want %q", header, lines[at-1], want)
		}
	}
	// A port never gets a hostname, so nothing above one may offer it a URL.
	for name := range cfg.Ports {
		at := slices.Index(lines, "[ports."+name+"]")
		if at > 0 && strings.HasPrefix(lines[at-1], "# https://") {
			t.Errorf("[ports.%s] is promised a hostname it will never have: %q", name, lines[at-1])
		}
	}
}

// "studio" is supabase's word for it. Someone opening the hostname is looking
// for supabase, so the route says so rather than making them learn the
// difference.
func TestInitLabelsStudioAsSupabase(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeStack(t, filepath.Join(repo, "supabase"), "project_id = \"x\"\n")
	t.Chdir(repo)

	exercise(t, "init")

	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	studio := cfg.Routes["studio"]
	if studio == nil {
		t.Fatalf("no studio route: %v", cfg.Routes)
	}
	if studio.Label != "supabase" {
		t.Errorf("studio label = %q, want %q", studio.Label, "supabase")
	}
}

// A service the stack turns off becomes a bare port, and grove refuses a label
// on one, so the label has to go with the hostname rather than the entry.
func TestInitDropsTheLabelWithTheHostname(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	writeStack(t, filepath.Join(repo, "supabase"), "project_id = \"x\"\n[studio]\nenabled = false\n")
	t.Chdir(repo)

	exercise(t, "init")

	// Loading is the assertion: a label under [ports.studio] is a config error.
	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatalf("the generated config does not load: %v", err)
	}
	if cfg.Ports["studio"] == nil {
		t.Errorf("a disabled studio kept its hostname: %v", cfg.Routes)
	}
}

// Nothing else the person reads at this point says the file exists, and it is
// the one tier above everything the file they are being handed resolves.
func TestInitSaysWhereTheOverrideFileSits(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	t.Chdir(repo)

	exercise(t, "init")

	if !strings.Contains(generated(t, repo), config.OverrideName) {
		t.Errorf("the written config never names %s:\n%s", config.OverrideName, generated(t, repo))
	}
}

// A Next or Vite project usually has one already, and init is the moment its
// meaning changes: those values now beat the ports and URLs grove leases.
func TestInitReportsAnOverrideFileAlreadyThere(t *testing.T) {
	repo := tempRepo(t, "app1")
	os.Remove(filepath.Join(repo, config.FileName))
	if err := os.WriteFile(filepath.Join(repo, config.OverrideName), []byte("API_KEY=mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	_, stdout, _ := exercise(t, "init")

	if !strings.Contains(stdout, config.OverrideName) {
		t.Errorf("output does not report the file it found:\n%s", stdout)
	}
}
