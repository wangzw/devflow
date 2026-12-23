package train

import (
	"context"
	"testing"

	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/metrics"
)

func TestProjectRecorderAddsProjectAndClonesLabels(t *testing.T) {
	base := &managerTestRecorder{}
	rec := projectMetricsRecorder{base: base, project: "acme/app"}
	labels := map[string]string{"method": "BranchHead", "outcome": "ok"}
	rec.RecordHistogram("devflow_github_request_duration_seconds", labels, 0.25)

	names, gotLabels, seconds := base.snapshot()
	if len(names) != 1 || names[0] != "devflow_github_request_duration_seconds" ||
		len(seconds) != 1 || seconds[0] != 0.25 {
		t.Fatalf("samples = %v/%v, want one request sample of 0.25s", names, seconds)
	}
	if len(gotLabels) != 1 {
		t.Fatalf("labels = %v, want one sample", gotLabels)
	}
	got := gotLabels[0]
	if len(got) != 3 || got["method"] != "BranchHead" || got["outcome"] != "ok" || got["project"] != "acme/app" {
		t.Errorf("sample labels = %v, want original labels plus project=acme/app", got)
	}
	if len(labels) != 2 {
		t.Errorf("caller labels mutated: %v", labels)
	}
	if _, ok := labels["project"]; ok {
		t.Errorf("caller labels gained project: %v", labels)
	}
	labels["method"] = "CheckRuns"
	delete(labels, "outcome")
	if got["method"] != "BranchHead" || got["outcome"] != "ok" {
		t.Errorf("recorded labels changed by caller mutation: %v", got)
	}

	rec.RecordHistogram("devflow_tick_duration_seconds", nil, 0.1)
	_, gotLabels, _ = base.snapshot()
	if len(gotLabels) != 2 || len(gotLabels[1]) != 1 || gotLabels[1]["project"] != "acme/app" {
		t.Errorf("nil labels sample = %v, want only project=acme/app", gotLabels)
	}
}

func TestProjectRecorderOverridesExistingProject(t *testing.T) {
	base := &managerTestRecorder{}
	rec := projectMetricsRecorder{base: base, project: "acme/real"}
	labels := map[string]string{"project": "wrong/other", "target": "main"}
	rec.RecordHistogram("devflow_tick_duration_seconds", labels, 0.5)

	_, gotLabels, _ := base.snapshot()
	if len(gotLabels) != 1 {
		t.Fatalf("labels = %v, want one sample", gotLabels)
	}
	got := gotLabels[0]
	if len(got) != 2 || got["project"] != "acme/real" || got["target"] != "main" {
		t.Errorf("sample labels = %v, want project=acme/real and target=main", got)
	}
	if labels["project"] != "wrong/other" || len(labels) != 2 {
		t.Errorf("caller labels mutated: %v", labels)
	}
}

func TestProjectRecorderNilBaseIsNoop(t *testing.T) {
	rec := projectMetricsRecorder{base: nil, project: "acme/app"}
	rec.RecordHistogram("devflow_github_request_duration_seconds", map[string]string{
		"method": "BranchHead", "outcome": "ok",
	}, 0.5)
	rec.RecordHistogram("devflow_tick_duration_seconds", nil, 0)
	var zero projectMetricsRecorder
	zero.RecordHistogram("devflow_tick_duration_seconds", map[string]string{"target": "main"}, 1)
}

func TestProjectRecorderIsolatesProjects(t *testing.T) {
	base := &managerTestRecorder{}
	one := projectMetricsRecorder{base: base, project: "acme/one"}
	two := projectMetricsRecorder{base: base, project: "acme/two"}
	shared := map[string]string{"target": "main"}
	one.RecordHistogram("devflow_tick_duration_seconds", shared, 0.1)
	two.RecordHistogram("devflow_tick_duration_seconds", shared, 0.2)

	_, labels, seconds := base.snapshot()
	if len(labels) != 2 || len(seconds) != 2 {
		t.Fatalf("samples = %v/%v, want two", labels, seconds)
	}
	if labels[0]["project"] != "acme/one" || labels[1]["project"] != "acme/two" {
		t.Fatalf("project labels = %q/%q, want acme/one and acme/two", labels[0]["project"], labels[1]["project"])
	}
	if len(labels[0]) != 2 || len(labels[1]) != 2 || labels[0]["target"] != "main" || labels[1]["target"] != "main" {
		t.Fatalf("labels = %v, want target=main plus project for each", labels)
	}
	labels[0]["project"] = "tampered"
	labels[0]["extra"] = "x"
	if labels[1]["project"] != "acme/two" || len(labels[1]) != 2 {
		t.Errorf("projects share labels map: %v", labels)
	}
	if len(shared) != 1 || shared["target"] != "main" {
		t.Errorf("shared caller labels mutated: %v", shared)
	}
}

func TestManagerRuntimeRecorderInjectsProjectForServiceAndGitHub(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	ext.setProjects(
		managerTestProject(81, "acme/one"),
		managerTestProject(82, "acme/two"),
	)
	clk := newManagerTestClock()
	recorder := &managerTestRecorder{}
	opts := managerTestOptions(t, ext, clk)
	opts.Recorder = recorder
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)

	runtimes := managerTestRuntimeSnapshot(m)
	projects := []struct {
		id   external.ProjectID
		name string
	}{
		{id: 81, name: "acme/one"},
		{id: 82, name: "acme/two"},
	}
	for _, project := range projects {
		rt := runtimes[project.id]
		if rt == nil || rt.svc == nil {
			t.Fatalf("runtime for %s missing after Start", project.name)
		}
		rt.svc.recordTickDuration("main", clk.Now())
	}

	configs := hook.snapshot()
	byProject := make(map[string]github.Config, len(configs))
	for _, cfg := range configs {
		byProject[cfg.Owner+"/"+cfg.Repo] = cfg
	}
	for _, project := range projects {
		cfg, ok := byProject[project.name]
		if !ok || cfg.Recorder == nil {
			t.Fatalf("factory config for %s = %+v, want recorder", project.name, cfg)
		}
		labels := map[string]string{"method": "BranchHead", "outcome": "ok"}
		cfg.Recorder.RecordHistogram("devflow_github_request_duration_seconds", labels, 0.3)
		if _, exists := labels["project"]; exists {
			t.Errorf("factory caller labels mutated for %s: %v", project.name, labels)
		}
		rt := runtimes[project.id]
		svcWrapper, ok := rt.svc.recorder.(projectMetricsRecorder)
		if !ok || svcWrapper.base != recorder || svcWrapper.project != project.name {
			t.Errorf("Service recorder for %s = %#v, want project wrapper", project.name, rt.svc.recorder)
		}
		factoryWrapper, ok := cfg.Recorder.(projectMetricsRecorder)
		if !ok || factoryWrapper.base != recorder || factoryWrapper.project != project.name {
			t.Errorf("factory recorder for %s = %#v, want project wrapper", project.name, cfg.Recorder)
		}
		if svcWrapper != factoryWrapper {
			t.Errorf("Service wrapper %#v != factory wrapper %#v", svcWrapper, factoryWrapper)
		}
	}

	names, labels, seconds := recorder.snapshot()
	if len(names) != 4 || len(labels) != 4 || len(seconds) != 4 {
		t.Fatalf("samples = %v/%v/%v, want four", names, labels, seconds)
	}
	for i, project := range projects {
		if names[i] != tickDurationMetricName {
			t.Errorf("sample %d name = %q, want %q", i, names[i], tickDurationMetricName)
		}
		if len(labels[i]) != 2 || labels[i]["target"] != "main" || labels[i]["project"] != project.name {
			t.Errorf("tick sample %d labels = %v, want target=main project=%s", i, labels[i], project.name)
		}
		if seconds[i] != 0 {
			t.Errorf("tick sample %d seconds = %v, want 0", i, seconds[i])
		}
	}
	for i, project := range projects {
		index := len(projects) + i
		if names[index] != "devflow_github_request_duration_seconds" {
			t.Errorf("sample %d name = %q, want GitHub request metric", index, names[index])
		}
		if len(labels[index]) != 3 || labels[index]["method"] != "BranchHead" ||
			labels[index]["outcome"] != "ok" || labels[index]["project"] != project.name {
			t.Errorf("request sample %d labels = %v, want method/outcome/project=%s", index, labels[index], project.name)
		}
		if seconds[index] != 0.3 {
			t.Errorf("request sample %d seconds = %v, want 0.3", index, seconds[index])
		}
	}

	m.recorder.RecordHistogram("devflow_tick_duration_seconds", map[string]string{"target": "main"}, 0.1)
	_, labels, _ = recorder.snapshot()
	direct := labels[len(labels)-1]
	if len(direct) != 1 || direct["target"] != "main" {
		t.Errorf("manager recorder sample = %v, want unlabelled target=main", direct)
	}
	managerTestStop(t, m)
}

func TestManagerRuntimeRestRecorderUsesProjectWrapper(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	ext.setProjects(
		managerTestProject(91, "acme/one"),
		managerTestProject(92, "acme/two"),
	)
	recorder, reader := metrics.NewWithMeterProvider(nil, nil)
	opts := managerTestOptions(t, ext, newManagerTestClock())
	opts.Recorder = recorder
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)

	runtimes := managerTestRuntimeSnapshot(m)
	configs := hook.snapshot()
	byProject := make(map[string]github.Config, len(configs))
	for _, cfg := range configs {
		byProject[cfg.Owner+"/"+cfg.Repo] = cfg
	}
	for _, project := range []struct {
		id   external.ProjectID
		name string
	}{
		{id: 91, name: "acme/one"},
		{id: 92, name: "acme/two"},
	} {
		cfg, ok := byProject[project.name]
		if !ok || cfg.Recorder == nil {
			t.Fatalf("factory config for %s = %+v, want recorder", project.name, cfg)
		}
		labels := github.Labels{"method": "BranchHead", "outcome": "ok"}
		cfg.Recorder.RecordHistogram("devflow_github_request_duration_seconds", labels, 0.25)
		if _, ok := labels["project"]; ok {
			t.Errorf("caller labels mutated for %s: %v", project.name, labels)
		}
		cfg.Recorder.RecordHistogram("devflow_github_request_duration_seconds", github.Labels{
			"method": "CheckRuns", "outcome": "ok", "project": "wrong/wrong",
		}, 0.5)
		rt := runtimes[project.id]
		if rt == nil || rt.svc == nil {
			t.Fatalf("runtime for %s missing after Start", project.name)
		}
		svcWrapper, svcOK := rt.svc.recorder.(projectMetricsRecorder)
		factoryWrapper, factoryOK := cfg.Recorder.(projectMetricsRecorder)
		if !svcOK || !factoryOK || svcWrapper != factoryWrapper || svcWrapper.base != recorder || svcWrapper.project != project.name {
			t.Errorf("wrapper for %s: Service=%#v factory=%#v, want matching project wrappers", project.name, rt.svc.recorder, cfg.Recorder)
		}
	}

	histograms := reader.Histograms()
	if len(histograms) != 4 {
		t.Fatalf("histograms = %+v, want four project series", histograms)
	}
	seen := make(map[string]float64, len(histograms))
	for _, histogram := range histograms {
		if histogram.Name != "devflow_github_request_duration_seconds" {
			t.Errorf("histogram name = %q, want devflow_github_request_duration_seconds", histogram.Name)
		}
		if histogram.Count != 1 {
			t.Errorf("histogram %v count = %d, want 1", histogram.Labels, histogram.Count)
		}
		project := histogram.Labels["project"]
		if project != "acme/one" && project != "acme/two" {
			t.Errorf("histogram project label = %q, want acme/one or acme/two", project)
		}
		if len(histogram.Labels) != 3 || histogram.Labels["outcome"] != "ok" {
			t.Errorf("histogram labels = %v, want method/outcome/project", histogram.Labels)
		}
		seen[project+"/"+histogram.Labels["method"]] = histogram.Sum
	}
	for _, key := range []string{
		"acme/one/BranchHead", "acme/one/CheckRuns",
		"acme/two/BranchHead", "acme/two/CheckRuns",
	} {
		if _, ok := seen[key]; !ok {
			t.Errorf("missing series %s in %v", key, seen)
		}
	}
	if seen["acme/one/BranchHead"] != 0.25 || seen["acme/two/BranchHead"] != 0.25 ||
		seen["acme/one/CheckRuns"] != 0.5 || seen["acme/two/CheckRuns"] != 0.5 {
		t.Errorf("series sums = %v, want 0.25 for BranchHead and 0.5 for CheckRuns", seen)
	}
	managerTestStop(t, m)
}

func TestManagerWithoutRecorderUsesNoopAndRecordsNoHistograms(t *testing.T) {
	managerTestUseBaselineSeams(t)
	ext := &managerTestExternal{}
	project := managerTestProject(101, "acme/noop")
	ext.setProjects(project)
	clk := newManagerTestClock()
	sessions := &managerResolveSessions{}
	sessions.setProjectFactory(func(string) external.Project { return project })
	opts := managerTestOptions(t, ext, clk)
	opts.Sessions = sessions
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	reader := serviceTestRequireMetricsNoop(t, m.recorder)
	managerTestStart(t, m, nil)

	rt := managerTestRuntimeSnapshot(m)[project.ID]
	if rt == nil || rt.svc == nil {
		t.Fatal("project runtime missing after Start")
	}
	svcWrapper, ok := rt.svc.recorder.(projectMetricsRecorder)
	if !ok || svcWrapper.base != m.recorder || svcWrapper.project != project.Name {
		t.Errorf("Service recorder = %#v, want project wrapper for %s", rt.svc.recorder, project.Name)
	}
	resolved, err := m.Resolve(context.Background(), project.Name)
	if err != nil || resolved != rt.svc {
		t.Fatalf("Resolve() = (%p, %v), want runtime service %p", resolved, err, rt.svc)
	}

	configs := hook.snapshot()
	if len(configs) != 1 || configs[0].Recorder == nil {
		t.Fatalf("factory configs = %+v, want one config with recorder", configs)
	}
	configs[0].Recorder.RecordHistogram("devflow_github_request_duration_seconds", github.Labels{
		"method": "BranchHead", "outcome": "ok",
	}, 0.2)
	rt.svc.recordTickDuration("main", clk.Now())

	if got := reader.Histograms(); len(got) != 0 {
		t.Fatalf("histograms = %v, want none", got)
	}
	factoryWrapper, ok := configs[0].Recorder.(projectMetricsRecorder)
	if !ok || factoryWrapper.base != m.recorder || factoryWrapper.project != project.Name {
		t.Errorf("factory recorder = %#v, want project wrapper for %s", configs[0].Recorder, project.Name)
	}
	managerTestStop(t, m)
}
