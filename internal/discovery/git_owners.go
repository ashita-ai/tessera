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
	counts := map[string]int{}
	for _, line := range strings.Split(string(out), "\n") {
		author := strings.TrimSpace(line)
		if author != "" {
			counts[author]++
		}
	}
	if len(counts) == 0 {
		return nil, nil
	}
	type authorCount struct {
		name  string
		count int
	}
	list := make([]authorCount, 0, len(counts))
	for name, c := range counts {
		list = append(list, authorCount{name: name, count: c})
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
	return res, nil
}
