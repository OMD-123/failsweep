package settings

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ErrUnknownProject means that Detect found nothing that it knows.
var ErrUnknownProject = errors.New("cannot tell how this project runs its tests")

// Detect looks at the files in dir and returns settings to start with, and
// the name of the test tool.
func Detect(dir string) (Config, string, error) {
	has := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	mentions := func(word string, names ...string) bool {
		for _, n := range names {
			if b, err := os.ReadFile(filepath.Join(dir, n)); err == nil && strings.Contains(string(b), word) {
				return true
			}
		}
		return false
	}
	words := strings.Fields
	switch {
	case has("go.mod"):
		return Config{
			Command: words("go test -run ^{test}$ ./..."),
			List:    words("go test -list . ./..."), ListMatch: "^(Test|Example)",
		}, "go test", nil
	case has("package.json"):
		return detectNode(dir)
	case has("Cargo.toml"):
		return Config{
			Command: words("cargo test -- --exact {test}"),
			List:    words("cargo test -- --list"), ListMatch: "^(?P<name>.+): test$",
		}, "cargo test", nil
	case has("manage.py"):
		command := "python manage.py test --keepdb"
		if has("uv.lock") {
			command = "uv run python manage.py test --keepdb"
		}
		return Config{Command: words(command)}, "Django", nil
	case has("uv.lock"):
		return Config{
			Command: words("uv run pytest -q {test}"),
			List:    words("uv run pytest --collect-only -q"), ListMatch: "::",
		}, "uv", nil
	case has("pytest.ini"), has("conftest.py"), has("tests/conftest.py"),
		mentions("pytest", "pyproject.toml", "setup.cfg", "tox.ini", "requirements.txt", "requirements-dev.txt", "dev-requirements.txt"):
		return Config{
			Command: words("python -m pytest -q {test}"),
			List:    words("python -m pytest --collect-only -q"), ListMatch: "::",
		}, "pytest", nil
	case has("Gemfile") && has("spec"):
		return Config{Command: words("bundle exec rspec")}, "RSpec", nil
	}
	return Config{}, "", ErrUnknownProject
}

func detectNode(dir string) (Config, string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return Config{}, "", err
	}
	var p struct {
		Scripts                       map[string]string
		Dependencies, DevDependencies map[string]string
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return Config{}, "", errors.New("package.json is not valid JSON")
	}
	uses := func(name string) bool { return p.Dependencies[name] != "" || p.DevDependencies[name] != "" }
	switch {
	case uses("vitest"):
		return Config{
			Command: strings.Fields("npx vitest run {test}"),
			List:    strings.Fields("npx vitest list --filesOnly"), ListMatch: `\.[cm]?[jt]sx?$`,
		}, "Vitest", nil
	case uses("jest"):
		return Config{
			Command: strings.Fields("npx jest --runTestsByPath {test}"),
			List:    strings.Fields("npx jest --listTests"), ListMatch: `\.[cm]?[jt]sx?$`,
		}, "Jest", nil
	case p.Scripts["test"] != "":
		return Config{Command: []string{"npm", "test"}}, "npm test", nil
	}
	return Config{}, "", ErrUnknownProject
}
