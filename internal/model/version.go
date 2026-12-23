package model

import (
	"strconv"
	"strings"
)

// AtLeastVersion compares a version such as v3.6.7. An unknown one is not.
func AtLeastVersion(version string, major, minor int) bool {
	a, b, ok := splitVersion(version)
	return ok && (a > major || a == major && b >= minor)
}

// BeforeVersion compares a version such as v2.12.3. An unknown one is not.
func BeforeVersion(version string, major, minor int) bool {
	_, _, ok := splitVersion(version)
	return ok && !AtLeastVersion(version, major, minor)
}

func splitVersion(version string) (major, minor int, ok bool) {
	parts := strings.SplitN(strings.TrimPrefix(version, "v"), ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	return major, minor, err1 == nil && err2 == nil
}
