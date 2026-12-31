package settings

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if c, err := Load(path, false); err != nil || c.Command != nil {
		t.Errorf("got %+v, %v", c, err)
	}
	if _, err := Load(path, true); err == nil {
		t.Error("a file that was asked for must exist")
	}
	want := Config{Command: []string{"go", "test", "<&>"}, Budget: "5m", Accepted: []Accepted{{ID: "a", Reason: "fine"}}}
	if err := want.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path, true)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "<&>") {
		t.Errorf("got %s", raw)
	}
	if d, err := got.TimeBudget(time.Hour); err != nil || d != 5*time.Minute {
		t.Errorf("got %s, %v", d, err)
	}
	for text, want := range map[string]string{
		"{\n\"comand\": []}":          "comand",
		"{\n\n\"tests\": 5}":          "near line 3",
		"{} {}":                       "more text",
		`{"accepted": [{"id": "a"}]}`: "needs an id and a reason",
		"":                            "EOF",
	} {
		write(t, path, text)
		if _, err := Load(path, true); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v", text, err)
		}
	}
	if _, err := (Config{Budget: "soon"}).TimeBudget(0); err == nil {
		t.Error("a bad budget must be an error")
	}
	if _, err := Compile([]string{"("}); err == nil {
		t.Error("a bad pattern must be an error")
	}
}

func TestNames(t *testing.T) {
	for _, c := range []struct{ out, match, want string }{
		{"TestA\r\nTestB\nTestA\nok  \tshop\t0.1s\n", "^(Test|Example)", "TestA TestB"},
		{"a/b_test.py::test_x\n\n1 test collected in 0.1s\n", "::", "a/b_test.py::test_x"},
		{"shop::buys: test\n\n1 test, 0 benchmarks\n", "^(?P<name>.+): test$", "shop::buys"},
	} {
		got, err := Names(c.out, c.match)
		if err != nil || strings.Join(got, " ") != c.want {
			t.Errorf("%q: got %q, %v", c.out, got, err)
		}
	}
}

func TestDetect(t *testing.T) {
	for _, c := range []struct{ file, text, want string }{
		{"go.mod", "module x", "go test"},
		{"package.json", `{"devDependencies": {"vitest": "3"}}`, "Vitest"},
		{"package.json", `{"dependencies": {"jest": "30"}}`, "Jest"},
		{"package.json", `{"scripts": {"test": "node --test"}}`, "npm test"},
		{"package.json", `{}`, ""},
		{"package.json", `{`, ""},
		{"pyproject.toml", "[tool.pytest.ini_options]", "pytest"},
		{"tests/conftest.py", "", "pytest"},
		{"manage.py", "", "Django"},
		{"Cargo.toml", "", "cargo test"},
		{"README.md", "", ""},
	} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, c.file), c.text)
		got, tool, err := Detect(dir)
		if tool != c.want || (err != nil) != (c.want == "") || c.want != "" && len(got.Command) == 0 {
			t.Errorf("%s %s: got %q, %v", c.file, c.text, tool, err)
		}
	}
	if _, _, err := Detect(t.TempDir()); !errors.Is(err, ErrUnknownProject) {
		t.Errorf("got %v", err)
	}
}

func TestDetectUV(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "uv.lock"), "version = 1\n")

	got, tool, err := Detect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if tool != "uv" {
		t.Fatalf("tool = %q, want uv", tool)
	}
	if want := []string{"uv", "run", "pytest", "-q", "{test}"}; !reflect.DeepEqual(got.Command, want) {
		t.Errorf("command = %#v, want %#v", got.Command, want)
	}
	if want := []string{"uv", "run", "pytest", "--collect-only", "-q"}; !reflect.DeepEqual(got.List, want) {
		t.Errorf("list = %#v, want %#v", got.List, want)
	}
	if got.ListMatch != "::" {
		t.Errorf("listMatch = %q, want ::", got.ListMatch)
	}

	dir = t.TempDir()
	write(t, filepath.Join(dir, "uv.lock"), "version = 1\n")
	write(t, filepath.Join(dir, "manage.py"), "")
	got, tool, err = Detect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if tool != "Django" {
		t.Fatalf("tool with uv.lock and manage.py = %q, want Django", tool)
	}
	if want := []string{"uv", "run", "python", "manage.py", "test", "--keepdb"}; !reflect.DeepEqual(got.Command, want) {
		t.Errorf("command with uv.lock and manage.py = %#v, want %#v", got.Command, want)
	}

	dir = t.TempDir()
	write(t, filepath.Join(dir, "pyproject.toml"), "[tool.pytest.ini_options]\n")
	got, tool, err = Detect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if tool != "pytest" {
		t.Fatalf("tool without uv.lock = %q, want pytest", tool)
	}
	if want := []string{"python", "-m", "pytest", "-q", "{test}"}; !reflect.DeepEqual(got.Command, want) {
		t.Errorf("command without uv.lock = %#v, want %#v", got.Command, want)
	}
}
