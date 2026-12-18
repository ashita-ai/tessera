package coordinator

import (
	"slices"
	"strings"
	"testing"
)

func TestProducerArtifacts(t *testing.T) {
	a := "api=sha256:" + strings.Repeat("1", 64)
	b := "worker.v1=sha256:" + strings.Repeat("2", 64)
	other := "api=sha256:" + strings.Repeat("3", 64)
	input := []string{b, a}
	got, err := ProducerArtifacts(input)
	if err != nil || !slices.Equal(got, []string{a, b}) || input[0] != b {
		t.Fatal(got, err, input)
	}
	for _, bad := range [][]string{{a, other}, {b, b}, {"../" + a}, {strings.ToUpper(a)}, {strings.Replace(a, "sha256", "SHA256", 1)}, {a[3:]}, {a + " "}, {a[:len(a)-1]}, {"api=sha256:" + strings.Repeat("0", 64)}, {"api=sha256:" + strings.Repeat("z", 64)}, {strings.Repeat("a", 64) + a[3:]}, make([]string, 17)} {
		if _, err := ProducerArtifacts(bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}
