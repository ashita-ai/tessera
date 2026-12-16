package discovery

import (
	"context"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// Services built from the same directory share its history. Retry one failed
// lookup per scan so a transient Git failure need not drop a contributor.
// A persistently unavailable repository costs at most one extra invocation.
func collectGitOwners(byDir map[string][]string, read func(string) ([]string, error)) map[string][]string {
	owners := make(map[string][]string, len(byDir))
	retried := false
	for _, dir := range sortedKeys(byDir) {
		names, err := read(dir)
		if err != nil && !retried {
			retried = true
			names, err = read(dir)
		}
		if err == nil {
			owners[dir] = names
		}
	}
	return owners
}

func inferGitOwners(absRoot, rootPath string) ([]string, error) {
	const maxOwners = 3
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	args := []string{"--literal-pathspecs", "log", "-n", "50", "--format=%an"}
	if rootPath != "" {
		args = append(args, "--", rootPath)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = absRoot
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return rankGitOwners(strings.Split(string(out), "\n"), maxOwners), nil
}

func gitOwnerKey(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), ""))
}

func normalizeGitOwnerDisplay(name string) string {
	return strings.Join(strings.Fields(name), " ")
}

func preferOwnerDisplay(a string, countA int, b string, countB int) bool {
	aHasSpace := strings.ContainsRune(a, ' ')
	bHasSpace := strings.ContainsRune(b, ' ')
	if aHasSpace != bHasSpace {
		return aHasSpace
	}
	if countA != countB {
		return countA > countB
	}
	aHasUpper := a != strings.ToLower(a)
	bHasUpper := b != strings.ToLower(b)
	if aHasUpper != bHasUpper {
		return aHasUpper
	}
	return a < b
}

func rankGitOwners(lines []string, maxOwners int) []string {
	type ownerGroup struct {
		total    int
		variants map[string]int
	}
	groups := map[string]*ownerGroup{}
	for _, line := range lines {
		display := normalizeGitOwnerDisplay(line)
		key := gitOwnerKey(display)
		if key == "" {
			continue
		}
		g := groups[key]
		if g == nil {
			g = &ownerGroup{variants: map[string]int{}}
			groups[key] = g
		}
		g.total++
		g.variants[display]++
	}
	if len(groups) == 0 {
		return nil
	}
	type authorCount struct {
		name  string
		count int
	}
	list := make([]authorCount, 0, len(groups))
	for _, g := range groups {
		bestName := ""
		bestCount := 0
		for variant, c := range g.variants {
			if bestName == "" || preferOwnerDisplay(variant, c, bestName, bestCount) {
				bestName = variant
				bestCount = c
			}
		}
		list = append(list, authorCount{name: bestName, count: g.total})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].name < list[j].name
	})
	if len(list) > maxOwners {
		list = list[:maxOwners]
	}
	res := make([]string, 0, len(list))
	for _, item := range list {
		res = append(res, item.name)
	}
	return res
}
