package domain

import (
	"encoding/hex"
	"strings"
)

// FullGitCommit checks the spelling of a nonzero Git object ID. Resolving
// the commit and checking its contents requires the caller's repository.
func FullGitCommit(sha string) bool {
	if len(sha) != 40 && len(sha) != 64 || strings.Trim(sha, "0") == "" || strings.ToLower(sha) != sha {
		return false
	}
	_, err := hex.DecodeString(sha)
	return err == nil
}
