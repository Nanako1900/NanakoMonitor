package version_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

var releaseTagRegex = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

func TestVersionMatchesContractTagAndSingleSourceOfTruth(t *testing.T) {
	t.Parallel()

	if !releaseTagRegex.MatchString(version.Version) {
		t.Fatalf("version.Version = %q does not match release tag pattern %s", version.Version, releaseTagRegex.String())
	}

	dockerfileBytes, err := os.ReadFile(filepath.Join("..", "..", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	dockerfile := string(dockerfileBytes)

	// Guard against re-introducing a duplicate hardcoded release version in Dockerfile (NNK-8 / NNK-16).
	hardcodedArgRe := regexp.MustCompile(`(?m)^\s*ARG\s+VERSION\s*=\s*"?v[0-9]+`)
	if loc := hardcodedArgRe.FindString(dockerfile); loc != "" {
		t.Fatalf("Dockerfile must not hardcode a default release version (found %q); internal/version/version.go is the single source of truth", strings.TrimSpace(loc))
	}
	if !strings.Contains(dockerfile, `ARG VERSION=""`) {
		t.Fatalf("expected Dockerfile to declare ARG VERSION=\"\" so default builds inherit internal/version/version.go")
	}
}
