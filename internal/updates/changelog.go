package updates

import "strings"

// ChangelogSection returns the body of the CHANGELOG.md section for version
// ("## 1.5.0", "## [1.5.0] - 2026-12-20" or "## Unreleased"), without its
// heading or surrounding blank lines. It returns "" when there is no section.
func ChangelogSection(changelog, version string) string {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if version == "" {
		return ""
	}
	changelog = strings.ReplaceAll(changelog, "\r\n", "\n")
	lines := strings.Split(changelog, "\n")
	var body []string
	inside := false
	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			if inside {
				break
			}
			if sectionHeadingVersion(line) == version {
				inside = true
			}
			continue
		}
		if inside {
			body = append(body, line)
		}
	}
	return strings.TrimSpace(strings.Join(body, "\n"))
}

// sectionHeadingVersion extracts the version token of a "## ..." heading:
// the first whitespace-separated field with square brackets removed.
func sectionHeadingVersion(line string) string {
	heading := strings.TrimSpace(strings.TrimPrefix(line, "##"))
	heading = strings.ReplaceAll(heading, "[", "")
	heading = strings.ReplaceAll(heading, "]", "")
	fields := strings.Fields(heading)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}
