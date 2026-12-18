package discovery

import (
	"slices"
	"testing"
	"testing/fstest"

	"github.com/ashita-ai/tessera/internal/sqluse"
)

func TestSQLReferences(t *testing.T) {
	for _, tc := range []struct {
		file, body string
		lines      []int
	}{
		{"Reader.java", `import org.springframework.data.jpa.repository.Query;
interface Reader {
  @Query(value="SELECT "
         + "(SELECT SUM(total) FROM invoices) - "
         + "(SELECT SUM(total) FROM invoices)",
         nativeQuery = true)
  int balance();
  @Query("SELECT total FROM invoices") int jpql();
  @Query(nativeQuery=false, value="SELECT total FROM invoices") int other();
  // @Query(nativeQuery=true,value="SELECT total FROM invoices")
}`, []int{4, 5}},
		{"Widget.java", `import jakarta.persistence.Entity;
@Entity @Table(name="invoices")
public class Widget {
    @Column(name="total") long total;
    @Column(name="total", table="others") long other;
}`, []int{4}},
		{"Other.java", `import javax.persistence.Entity;
@Entity @Table(name="invoices")
class Other {}
@Entity @Table(name="other")
class Different { @Column(name="total") int total; }`, nil},
		{"read.go", "package main\n//line other.go:999\nvar s=`SELECT\n total FROM invoices`\n// `SELECT total FROM invoices`\nvar d=\"SELECT total FROM invoices\"+suffix\n", []int{4}},
		{"read.rs", `fn read() {
  /* outer /* "SELECT total FROM invoices" */ */
  db.prepare("SELECT i.total
      FROM invoices i, customers c")?;
  db.execute(r##"INSERT INTO invoices VALUES(?,?)"##, args)?;
  db.execute("UPDATE invoices SET total = ?", args)?;
  // "SELECT total FROM invoices"
  db.execute("SELECT total FROM invoices_{id}", args)?;
}`, []int{3, 5, 6}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			var lines []int
			ok := SQLReferences(tc.file, []byte(tc.body), sqluse.Target{Relation: "invoices", Column: "total"}, func(s sqluse.Site) { lines = append(lines, s.Line) })
			if !ok || !slices.Equal(lines, tc.lines) {
				t.Fatal(ok, lines)
			}
		})
	}
}

func TestSQLFiles(t *testing.T) {
	tree := fstest.MapFS{}
	for _, name := range []string{"vendor/query.sql", "node_modules/query.sql", "testdata/query.sql", "src/test/java/A.java", "build/query.sql", ".git/query.sql", "part_test.go", "queries.sql"} {
		tree[name] = &fstest.MapFile{Data: []byte("SELECT 1")}
	}
	tree["big.sql"] = &fstest.MapFile{Data: make([]byte, maxSQLSource+1)}
	tree["broken.sql"] = &fstest.MapFile{Data: []byte{0}}
	got := SQLFiles(t.Context(), tree, func(name string, data []byte) bool {
		if name != "queries.sql" || string(data) != "SELECT 1" {
			t.Fatal(name)
		}
		return false
	})
	if got.Files != 1 || got.Skipped != 2 || got.Partial != 1 || got.Truncated {
		t.Fatalf("%+v", got)
	}
}

// Only the literal at the beginning of a Go concatenation can establish
// the target. Never interpret later pieces as independent SQL statements.
func TestGoSQLUpdatePrefix(t *testing.T) {
	for _, tc := range []struct {
		body string
		line int
	}{
		{"UPDATE invoices SET total=$1 WHERE id=", 1},
		{"WITH ok AS (\nUPDATE public.invoices AS i\nSET code = CASE WHEN i.value IS DISTINCT FROM fn($1,$2) THEN 1 ELSE 2 END,\n total=COALESCE($4,0), next=CASE WHEN ", 4},
		{"UPDATE invoices SET \"total\" = ", 1},
		{"UPDATE invoices SET x=fn(1, total=$1) WHERE ", 0},
		{"UPDATE invoices SET other=1 WHERE total=$1 AND ", 0},
		{"UPDATE invoices SET other=total, tax=0 FROM accounts WHERE ", 0},
		{"UPDATE invoices SET other='total=1,' WHERE ", 0},
		{"UPDATE invoices SET other=1 -- ,total=1\nWHERE ", 0},
		{"UPDATE invoices SET to", 0},
		{"UPDATE others SET total=1 FROM invoices WHERE ", 0},
		{"UPDATE invoices SET x=1, total", 0},
		{"SELECT total FROM invoices WHERE ", 0},
		{"WITH ok AS (SELECT total FROM invoices WHERE ", 0},
		{"INSERT INTO invoices(total) VALUES(", 0},
	} {
		body := "package api\nvar q=`" + tc.body + "` + dynamic + `UPDATE invoices SET total=2`"
		var sites []sqluse.Site
		ok := SQLReferences("invoices.go", []byte(body), sqluse.Target{Relation: "invoices", Column: "total"}, func(s sqluse.Site) { sites = append(sites, s) })
		if tc.line == 0 {
			if !ok || len(sites) != 0 {
				t.Errorf("unexpected match %q %v", tc.body, sites)
			}
		} else if ok || len(sites) != 1 || sites[0].Kind != "update" || sites[0].Line != tc.line+1 || sites[0].Evidence != "assignment_prefix" {
			t.Errorf("wanted partial assignment for %q, got %v %t", tc.body, sites, ok)
		}
	}
}
