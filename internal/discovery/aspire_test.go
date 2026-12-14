package discovery_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func scanAspire(t *testing.T, files map[string]string) *discovery.AutoDetectResult {
	t.Helper()
	root := t.TempDir()
	for file, body := range files {
		mustWriteFile(t, filepath.Join(root, file), body)
	}
	got, err := discovery.AutoDetectWithOptions(root, discovery.AutoDetectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAspireDiscoversApplicationsReferencesAndContracts(t *testing.T) {
	got := scanAspire(t, map[string]string{
		"src/Host/AppHost.cs": `var app = DistributedApplication.CreateBuilder(args);
var queue = app.AddRabbitMQ("letters");
var db = app.AddPostgres("warehouse").AddDatabase("archive");
var reports = app.AddProject<Projects.Reports_Worker>("reports")
    .WithReference(db).WaitFor(queue);
var ui = app.AddDotnetProject("portal", "../Portal", options => options.LaunchProfileName = "http")
    .WithReference(reports).WithReference(queue);
app.AddProject("worker", @"..\Job\Job.csproj").WithReference(db);
ui.WithReference(db, optional: true);
app.AddYarp("gateway").WithReference(ui);
app.Build().Run();`,
		"src/Host/Host.csproj": `<Project><ItemGroup>
			<ProjectReference Include="..\Reports.Worker\Reports.Worker.csproj" />
		</ItemGroup></Project>`,
		"src/Reports.Worker/Reports.Worker.csproj": "<Project/>",
		"archive/Reports.Worker.csproj":            "<Project/>",
		"src/Job/Job.csproj":                       "<Project/>",
		"src/Portal/Portal.csproj":                 "<Project/>",
		"src/Reports.Worker/openapi.yaml": `openapi: 3.0.3
info: {title: Reports, version: 1.0.0}
paths:
  /status:
    get:
      responses:
        "200": {description: Ready}
`,
	})
	kinds := map[string]domain.NodeKind{}
	roots := map[string]string{}
	for _, service := range got.Services {
		if service.Source != "aspire" {
			t.Errorf("unexpected source: %+v", service)
		}
		kinds[service.Name] = service.Kind
		if service.RootPath != "" {
			if service.Language != "csharp" {
				t.Errorf("project language = %q", service.Language)
			}
			roots[service.Name] = service.RootPath
		}
	}
	if !reflect.DeepEqual(kinds, map[string]domain.NodeKind{
		"reports": domain.NodeService, "portal": domain.NodeService, "worker": domain.NodeService, "gateway": domain.NodeService,
		"archive": domain.NodeDatabase, "warehouse": domain.NodeDatabase, "letters": domain.NodeQueue,
	}) {
		t.Errorf("unexpected resources: %v", kinds)
	}
	if !reflect.DeepEqual(roots, map[string]string{"reports": "src/Reports.Worker", "worker": "src/Job", "portal": "src/Portal"}) {
		t.Errorf("unexpected project roots: %v", roots)
	}

	links := map[string]string{}
	for _, dep := range got.Dependencies {
		if !strings.HasPrefix(dep.Source, "aspire:") {
			continue
		}
		if dep.OperationKey != "*" {
			t.Errorf("guessed operation: %+v", dep)
		}
		links[dep.Consumer+"->"+dep.Producer] = dep.Source + " " + dep.Evidence
	}
	if !reflect.DeepEqual(links, map[string]string{
		"archive->warehouse": "aspire:database src/Host/AppHost.cs:3",
		"reports->archive":   "aspire:reference src/Host/AppHost.cs:5",
		"portal->reports":    "aspire:reference src/Host/AppHost.cs:7",
		"portal->letters":    "aspire:reference src/Host/AppHost.cs:7",
		"worker->archive":    "aspire:reference src/Host/AppHost.cs:8",
		"portal->archive":    "aspire:reference src/Host/AppHost.cs:9",
		"gateway->portal":    "aspire:reference src/Host/AppHost.cs:10",
	}) {
		t.Errorf("unexpected references: %v", links)
	}
	if len(got.Specs) != 1 || got.Specs[0].ServiceName != "reports" {
		t.Fatalf("contract ownership: %+v", got.Specs)
	}
	_, _, syncer, team := setupDiscoveryTest(t)
	imported, err := syncer.ScanAndImport(t.Context(), got.RootDir, team.ID, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(imported.Report.Errors) != 0 || imported.Report.ContractsPublished != 1 {
		t.Fatal(imported.Report)
	}
}

func TestAspireRespectsExplicitOwners(t *testing.T) {
	got := scanAspire(t, map[string]string{
		"Host/Program.cs": `var builder = DistributedApplication.CreateBuilder(args);
var store = builder.AddProject<Projects.Records>("records");
var wrong = builder.AddProject<Projects.Other>("existing");
builder.AddProject("reader", "../View/View.csproj").WithReference(store).WithReference(wrong);`,
		"Store/Records.csproj":  "<Project/>",
		"Store/tessera.yaml":    "service: canonical\n",
		"Other/Other.csproj":    "<Project/>",
		"Existing/tessera.yaml": "service: existing\n",
		"View/View.csproj":      "<Project/>",
	})
	owners := map[string]string{}
	for _, s := range got.Services {
		owners[s.Name] = s.Source + " " + s.RootPath
	}
	if !reflect.DeepEqual(owners, map[string]string{
		"reader": "aspire View", "canonical": "tessera.yaml Store", "existing": "tessera.yaml Existing",
	}) {
		t.Errorf("unexpected owners: %v", owners)
	}
	if len(got.Dependencies) != 1 || got.Dependencies[0].Consumer != "reader" || got.Dependencies[0].Producer != "canonical" {
		t.Errorf("unexpected dependencies: %+v", got.Dependencies)
	}
}

func TestAspireRejectsAmbiguousAndDisabledProjects(t *testing.T) {
	got := scanAspire(t, map[string]string{
		"Host/AppHost.cs": `var b = DistributedApplication.CreateBuilder(args);
var unique = b.AddProject<Projects.Unique>("unique");
b.AddProject<Projects.Shared>("ambiguous").WithReference(unique);
b.AddProject<Projects.Disabled>("disabled");
b.AddDotnetProject("multi", "../Multi");
b.AddDotnetProject("duplicate", "../A").WithReference(unique);
b.AddDotnetProject("duplicate", "../B");
b.AddDotnetProject("first", "../Repeated");
b.AddDotnetProject("second", "../Repeated");
b.AddProject("escape", "../../Unique/Unique.csproj");
b.AddProject("missing", "../Missing.csproj");`,
		"Host/Host.csproj": `<Project><ItemGroup>
			<ProjectReference Include="../Unique/Unique.csproj" />
			<ProjectReference Include="../A/Shared.csproj" />
			<ProjectReference Include="../B/Shared.csproj" />
			<ProjectReference Include="../Disabled/Disabled.csproj" IsAspireProjectResource="false" />
		</ItemGroup></Project>`,
		"Unique/Unique.csproj":     "<Project/>",
		"Disabled/Disabled.csproj": "<Project/>",
		"A/Shared.csproj":          "<Project/>",
		"B/Shared.csproj":          "<Project/>",
		"Multi/One.csproj":         "<Project/>",
		"Multi/Two.csproj":         "<Project/>",
		"Repeated/Repeated.csproj": "<Project/>",
	})
	if len(got.Services) != 1 || got.Services[0].Name != "unique" || len(got.Dependencies) != 0 {
		t.Fatalf("ambiguous resources or edges: %+v %+v", got.Services, got.Dependencies)
	}
}

func TestAspireIgnoresDecoysAndDynamicReferences(t *testing.T) {
	const decoy = `var builder = DistributedApplication.CreateBuilder(args); builder.AddRedis("unused");`
	got := scanAspire(t, map[string]string{
		"src/Host/Program.cs": `var builder = DistributedApplication.CreateBuilder(args);
// builder.AddRedis("comment");
var source = """
  "; builder.AddRedis("raw"); "
  """;
var path = @"quoted ""; builder.AddRedis(""verbatim"");";
var sink = builder.AddRedis("sink");
var project = builder.AddProject<Projects.Owner>("owner").WithEnvironment("private", "not-for-evidence");
builder.AddRedis("prefix" + suffix);
builder.AddRedis($"cache{suffix}");
if (enabled) { builder.AddRedis("conditional"); }
#if DEBUG
builder.AddRedis("debug");
#endif
project.WithReference(Choose(sink));
project.WithReference("private");
project.WaitFor(sink);
project = replacement;
project.WithReference(sink);`,
		"src/Owner/Owner.csproj":    "<Project/>",
		"src/Other/Program.cs":      `var app = WebApplication.CreateBuilder(args); app.AddRedis("unrelated");`,
		"src/Host.Tests/AppHost.cs": decoy,
		"obj/AppHost.cs":            decoy,
		"src/Huge/AppHost.cs":       strings.Repeat(" ", 512<<10) + decoy,
	})
	if len(got.Services) != 2 || got.Services[0].Name != "owner" || got.Services[1].Name != "sink" || len(got.Dependencies) != 0 {
		t.Fatalf("unexpected discovery: %+v %+v", got.Services, got.Dependencies)
	}
}

func TestAspireIsolatesHostsAndRejectsConflictingResourceNames(t *testing.T) {
	got := scanAspire(t, map[string]string{
		"One/Program.cs": `var app = DistributedApplication.CreateBuilder(args);
var cache = app.AddRedis("cache");
var queue = app.AddKafka("stream");
app.AddProject<Projects.Exporter>("exporter").WithReference(cache).WithReference(queue);`,
		"Two/AppHost.cs": `var app = DistributedApplication.CreateBuilder(args);
var cache = app.AddRedis("cache");
app.AddProject<Projects.Indexer>("indexer").WithReference(cache).WithReference(queue);`,
		"src/Exporter/Exporter.csproj": "<Project/>",
		"src/Indexer/Indexer.csproj":   "<Project/>",
	})
	if len(got.Services) != 3 {
		t.Errorf("host-local names conflated: %+v", got.Services)
	}
	for _, d := range got.Dependencies {
		if d.Consumer != "exporter" || d.Producer != "stream" {
			t.Errorf("ambiguous or cross-host edge: %+v", d)
		}
	}
}
