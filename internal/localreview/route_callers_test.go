package localreview

import "testing"

func TestFreezeCallerLinesRespectLiteralPathsAndOldHunks(t *testing.T) {
	p := newRangeFixture(t)
	const quoted = "client/reader [a] α.ts"
	const other = "client/reader a α.ts"
	const deleted = "client/deleted.ts"
	p.write(quoted, "keep\nold\n-- a/other.ts\nkeep2\nold2\n")
	p.write(other, "old\n")
	p.write(deleted, "old\n")
	base := p.save()
	p.write(quoted, "keep\nnew\nkeep2\nnew2\n")
	p.write(other, "new\n")
	p.git("rm", "-q", deleted)
	p.git("config", "diff.interHunkContext", "8")
	got, err := changedCallerLines(t.Context(), p.dir, base, "", map[string][]int{quoted: {5, 2, 4, 1, 3}, deleted: {1}}, false)
	if err != nil || len(got) != 4 || !got[quoted+":2"] || !got[quoted+":3"] || !got[quoted+":5"] || !got[deleted+":1"] {
		t.Fatalf("wrong base lines: %+v %v", got, err)
	}
	if _, err := changedCallerLines(t.Context(), p.dir, "HEAD", "", map[string][]int{quoted: {1}}, false); err == nil {
		t.Fatal("caller diff accepted a mutable ref")
	}
	if _, err := changedCallerLines(t.Context(), p.dir, base, "", map[string][]int{".": {1}}, false); err == nil {
		t.Fatal("caller diff accepted a project-wide path")
	}
}
