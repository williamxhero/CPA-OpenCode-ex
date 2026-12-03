package plugin

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fork-requirement: OCODE-15

func TestForkHomepageKeepsSeparateUpstreamGuide(t *testing.T) {
	readRoot := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	home := readRoot("README.md")
	title, _, _ := strings.Cut(home, "\n")
	if strings.TrimSpace(title) != "# CPA-OpenCode-ex" || !regexp.MustCompile(`\p{Han}`).MatchString(home) {
		t.Error("README.md must remain the Chinese fork homepage")
	}
	link := regexp.MustCompile(`\[([^\]\r\n]+)\]\(README-source\.md\)`)
	links := link.FindAllStringSubmatch(home, -1)
	if len(links) != 1 || !strings.Contains(links[0][1], "英文") {
		t.Error("fork homepage must link once to the separately labelled English guide")
	}
	if archive := readRoot("README-source.md"); !strings.HasPrefix(archive, "# OpenCode Go CLIProxyAPI Plugin\n") && !strings.HasPrefix(archive, "# OpenCode Go CLIProxyAPI Plugin\r\n") {
		t.Error("README-source.md must retain the upstream English guide")
	}
}
