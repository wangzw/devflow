package observe

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/metrics"
)

const observeMetricsMediaType = "text/plain; version=0.0.4; charset=utf-8"

func observeMetricsEnableConfig(c *host.Config) {
	c.Observe.Enabled = true
	c.Observe.Metrics = true
}

type observeMetricsSample struct {
	Name      string
	Labels    map[string]string
	LabelKeys []string
	Value     float64
	RawValue  string
	Line      string
}

type observeMetricsFamily struct {
	Name    string
	Help    string
	Type    string
	Samples []observeMetricsSample
}

type observeMetricsDocument struct {
	Body     string
	Families []*observeMetricsFamily
	ByName   map[string]*observeMetricsFamily
}

type observeMetricsHistogram struct {
	BaseLabels map[string]string
	Bounds     []float64
	Counts     []uint64
	Sum        float64
	Count      uint64
}

func observeMetricsGet(t testing.TB, client *observeL2HTTP, opts ...observeL2RequestOption) *observeL2Response {
	t.Helper()
	return client.MustDo(t, http.MethodGet, "", observeL2MetricsPath, nil, opts...)
}

func requireObserveMetricsSuccess(t testing.TB, resp *observeL2Response) *observeMetricsDocument {
	t.Helper()
	if resp.Status != http.StatusOK {
		t.Fatalf("observe l2: %s %s status = %d, want 200; body %s",
			resp.Method, resp.URL, resp.Status, strings.TrimSpace(resp.Text()))
	}
	if got := resp.Header.Get("Content-Type"); got != observeMetricsMediaType {
		t.Errorf("observe l2: %s %s Content-Type = %q, want %q",
			resp.Method, resp.URL, got, observeMetricsMediaType)
	}
	if got := resp.Header.Get(observeL2HeaderSchema); got != observeL2SchemaHeaderValue {
		t.Errorf("observe l2: %s %s %s = %q, want %q",
			resp.Method, resp.URL, observeL2HeaderSchema, got, observeL2SchemaHeaderValue)
	}
	if got := resp.Header.Get("Cache-Control"); got != observeL2CacheControl {
		t.Errorf("observe l2: %s %s Cache-Control = %q, want %q",
			resp.Method, resp.URL, got, observeL2CacheControl)
	}
	for _, name := range []string{observeL2HeaderCursor, observeL2HeaderETag, "Retry-After"} {
		if got := resp.Header.Get(name); got != "" {
			t.Errorf("observe l2: %s %s success header %s = %q, want absent",
				resp.Method, resp.URL, name, got)
		}
	}
	return parseObserveMetrics(t, resp.Body)
}

func parseObserveMetrics(t testing.TB, body []byte) *observeMetricsDocument {
	t.Helper()
	doc := &observeMetricsDocument{
		Body:   string(body),
		ByName: make(map[string]*observeMetricsFamily),
	}
	text := string(body)
	if text == "" {
		return doc
	}
	if !strings.HasSuffix(text, "\n") {
		t.Fatalf("observe l2: Prometheus body does not end with a newline:\n%s", text)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for index := 0; index < len(lines); {
		line := lines[index]
		if !strings.HasPrefix(line, "# HELP ") {
			t.Fatalf("observe l2: line %d = %q, want # HELP", index+1, line)
		}
		name, help, ok := parseObserveMetricsDirective(strings.TrimPrefix(line, "# HELP "))
		if !ok {
			t.Fatalf("observe l2: malformed HELP line %q", line)
		}
		index++
		if index >= len(lines) || !strings.HasPrefix(lines[index], "# TYPE ") {
			t.Fatalf("observe l2: metric %q lacks TYPE line after HELP", name)
		}
		typeName, familyType, ok := parseObserveMetricsDirective(strings.TrimPrefix(lines[index], "# TYPE "))
		if !ok || typeName != name {
			t.Fatalf("observe l2: malformed TYPE line %q for %q", lines[index], name)
		}
		index++
		family := &observeMetricsFamily{Name: name, Help: help, Type: familyType}
		for index < len(lines) && !strings.HasPrefix(lines[index], "# ") {
			sample := parseObserveMetricsSample(t, index+1, lines[index])
			family.Samples = append(family.Samples, sample)
			index++
		}
		if len(family.Samples) == 0 {
			t.Fatalf("observe l2: metric %q has no samples", name)
		}
		if _, duplicate := doc.ByName[name]; duplicate {
			t.Fatalf("observe l2: metric family %q appears twice", name)
		}
		doc.Families = append(doc.Families, family)
		doc.ByName[name] = family
	}
	return doc
}

func parseObserveMetricsDirective(rest string) (name, value string, ok bool) {
	name, value, found := strings.Cut(rest, " ")
	if !found || name == "" || value == "" {
		return "", "", false
	}
	return name, value, true
}

func parseObserveMetricsSample(t testing.TB, lineNumber int, line string) observeMetricsSample {
	t.Helper()
	open := strings.IndexByte(line, '{')
	space := strings.IndexByte(line, ' ')
	nameEnd := space
	if open >= 0 && (nameEnd < 0 || open < nameEnd) {
		nameEnd = open
	}
	if nameEnd <= 0 {
		t.Fatalf("observe l2: line %d = %q, want metric sample", lineNumber, line)
	}
	name := line[:nameEnd]
	sample := observeMetricsSample{Name: name, Labels: make(map[string]string), Line: line}
	valueStart := nameEnd
	if open >= 0 && open == nameEnd {
		closing, err := findObserveMetricsClosingBrace(line, open+1)
		if err != nil {
			t.Fatalf("observe l2: line %d = %q: %v", lineNumber, line, err)
		}
		labels, keys, err := parseObserveMetricsLabels(line[open+1 : closing])
		if err != nil {
			t.Fatalf("observe l2: line %d = %q: %v", lineNumber, line, err)
		}
		sample.Labels = labels
		sample.LabelKeys = keys
		valueStart = closing + 1
	}
	if valueStart >= len(line) || line[valueStart] != ' ' {
		t.Fatalf("observe l2: line %d = %q, want a space before the value", lineNumber, line)
	}
	rawValue := line[valueStart+1:]
	if rawValue == "" || strings.ContainsAny(rawValue, " \t") {
		t.Fatalf("observe l2: line %d = %q, invalid sample value", lineNumber, line)
	}
	value, err := parseObserveMetricsNumber(rawValue)
	if err != nil {
		t.Fatalf("observe l2: line %d = %q: %v", lineNumber, line, err)
	}
	sample.RawValue = rawValue
	sample.Value = value
	return sample
}

func findObserveMetricsClosingBrace(line string, start int) (int, error) {
	inQuotes := false
	escaped := false
	for index := start; index < len(line); index++ {
		char := line[index]
		if inQuotes {
			if escaped {
				escaped = false
				continue
			}
			switch char {
			case '\\':
				escaped = true
			case '"':
				inQuotes = false
			}
			continue
		}
		switch char {
		case '"':
			inQuotes = true
		case '}':
			return index, nil
		}
	}
	return 0, errObserveMetricsFormat("unterminated label block")
}

type observeMetricsFormatError string

func (e observeMetricsFormatError) Error() string { return string(e) }

func errObserveMetricsFormat(message string) error {
	return observeMetricsFormatError(message)
}

func parseObserveMetricsLabels(raw string) (map[string]string, []string, error) {
	labels := make(map[string]string)
	var keys []string
	if raw == "" {
		return labels, keys, nil
	}
	index := 0
	for index < len(raw) {
		eq := strings.IndexByte(raw[index:], '=')
		if eq <= 0 {
			return nil, nil, errObserveMetricsFormat("malformed label pair")
		}
		eq += index
		key := raw[index:eq]
		if strings.ContainsAny(key, " \t\"},") {
			return nil, nil, errObserveMetricsFormat("invalid label name")
		}
		if _, duplicate := labels[key]; duplicate {
			return nil, nil, errObserveMetricsFormat("duplicate label " + key)
		}
		index = eq + 1
		if index >= len(raw) || raw[index] != '"' {
			return nil, nil, errObserveMetricsFormat("label value is not quoted")
		}
		index++
		var value strings.Builder
		closed := false
		for index < len(raw) {
			char := raw[index]
			if char == '\\' {
				index++
				if index >= len(raw) {
					return nil, nil, errObserveMetricsFormat("trailing escape in label value")
				}
				switch raw[index] {
				case '\\':
					value.WriteByte('\\')
				case '"':
					value.WriteByte('"')
				case 'n':
					value.WriteByte('\n')
				default:
					return nil, nil, errObserveMetricsFormat("unknown label escape")
				}
				index++
				continue
			}
			if char == '"' {
				index++
				closed = true
				break
			}
			value.WriteByte(char)
			index++
		}
		if !closed {
			return nil, nil, errObserveMetricsFormat("unterminated label value")
		}
		labels[key] = value.String()
		keys = append(keys, key)
		if index == len(raw) {
			break
		}
		if raw[index] != ',' {
			return nil, nil, errObserveMetricsFormat("expected comma between labels")
		}
		index++
		if index == len(raw) {
			return nil, nil, errObserveMetricsFormat("trailing comma in labels")
		}
	}
	return labels, keys, nil
}

func parseObserveMetricsNumber(raw string) (float64, error) {
	switch raw {
	case "NaN":
		return math.NaN(), nil
	case "+Inf":
		return math.Inf(1), nil
	case "-Inf":
		return math.Inf(-1), nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, errObserveMetricsFormat("invalid number " + raw)
	}
	return value, nil
}

func requireObserveMetricsCatalogOnly(t testing.TB, doc *observeMetricsDocument) {
	t.Helper()
	for _, family := range doc.Families {
		def, ok := metrics.LookupMetric(family.Name)
		if !ok {
			t.Errorf("observe l2: emitted out-of-catalog metric family %q", family.Name)
			continue
		}
		if !strings.HasPrefix(family.Name, "devflow_") {
			t.Errorf("observe l2: metric family %q lacks devflow_ prefix", family.Name)
		}
		if family.Type != string(def.Type) {
			t.Errorf("observe l2: metric %q TYPE = %q, want %q", family.Name, family.Type, def.Type)
		}
		if family.Help != def.Help {
			t.Errorf("observe l2: metric %q HELP = %q, want %q", family.Name, family.Help, def.Help)
		}
		for _, sample := range family.Samples {
			baseLabels := make(map[string]string, len(sample.Labels))
			for key, value := range sample.Labels {
				if key == "le" && def.Type == metrics.MetricTypeHistogram {
					continue
				}
				baseLabels[key] = value
			}
			if !metrics.ValidLabels(def, baseLabels) {
				t.Errorf("observe l2: metric %q sample labels %v do not match the catalog %+v",
					family.Name, sample.Labels, def.Labels)
			}
			if def.Type == metrics.MetricTypeHistogram {
				switch sample.Name {
				case family.Name + "_bucket":
					if _, has := sample.Labels["le"]; !has {
						t.Errorf("observe l2: metric %q bucket sample lacks le: %q", family.Name, sample.Line)
					}
				case family.Name + "_sum", family.Name + "_count":
					if _, has := sample.Labels["le"]; has {
						t.Errorf("observe l2: metric %q %s sample carries le: %q", family.Name, sample.Name, sample.Line)
					}
				default:
					t.Errorf("observe l2: metric %q emitted unexpected histogram sample %q", family.Name, sample.Name)
				}
			} else if sample.Name != family.Name {
				t.Errorf("observe l2: metric %q emitted unexpected sample name %q", family.Name, sample.Name)
			}
		}
	}
}

func requireObserveMetricsSorted(t testing.TB, doc *observeMetricsDocument) {
	t.Helper()
	for index := 1; index < len(doc.Families); index++ {
		if doc.Families[index-1].Name >= doc.Families[index].Name {
			t.Errorf("observe l2: metric families not sorted: %q before %q",
				doc.Families[index-1].Name, doc.Families[index].Name)
		}
	}
	for _, family := range doc.Families {
		for _, sample := range family.Samples {
			keys := sample.LabelKeys
			if family.Type == "histogram" && sample.Name == family.Name+"_bucket" {
				if len(keys) == 0 || keys[len(keys)-1] != "le" {
					t.Errorf("observe l2: metric %q bucket does not place le last: %v in %q",
						family.Name, sample.LabelKeys, sample.Line)
				} else {
					keys = keys[:len(keys)-1]
				}
			}
			if !observeMetricsKeysSorted(keys) {
				t.Errorf("observe l2: metric %q label keys not sorted: %v in %q",
					family.Name, sample.LabelKeys, sample.Line)
			}
		}
		if family.Type == "histogram" {
			requireObserveMetricsHistogramOrder(t, family)
			continue
		}
		for index := 1; index < len(family.Samples); index++ {
			previous := family.Samples[index-1]
			current := family.Samples[index]
			if observeMetricsCompareLabels(previous.Labels, current.Labels) >= 0 {
				t.Errorf("observe l2: metric %q samples not sorted: %q before %q",
					family.Name, previous.Line, current.Line)
			}
		}
	}
}

func requireObserveMetricsHistogramOrder(t testing.TB, family *observeMetricsFamily) {
	t.Helper()
	index := 0
	var previousBase map[string]string
	for index < len(family.Samples) {
		first := family.Samples[index]
		if first.Name != family.Name+"_bucket" {
			t.Fatalf("observe l2: histogram %q starts series with %q", family.Name, first.Line)
		}
		base := observeMetricsLabelsWithout(first.Labels, "le")
		if previousBase != nil && observeMetricsCompareLabels(previousBase, base) >= 0 {
			t.Errorf("observe l2: histogram %q series not sorted at %q", family.Name, first.Line)
		}
		previousBound := math.Inf(-1)
		sawInf := false
		for index < len(family.Samples) {
			sample := family.Samples[index]
			if sample.Name != family.Name+"_bucket" {
				break
			}
			sampleBase := observeMetricsLabelsWithout(sample.Labels, "le")
			if !observeMetricsSameLabels(base, sampleBase) {
				t.Fatalf("observe l2: histogram %q bucket series interleaved: %q", family.Name, sample.Line)
			}
			rawLE, ok := sample.Labels["le"]
			if !ok {
				t.Fatalf("observe l2: histogram %q bucket lacks le: %q", family.Name, sample.Line)
			}
			if rawLE == "+Inf" {
				sawInf = true
			} else {
				if sawInf {
					t.Errorf("observe l2: histogram %q has a bucket after +Inf: %q", family.Name, sample.Line)
				}
				bound, err := strconv.ParseFloat(rawLE, 64)
				if err != nil || bound <= previousBound {
					t.Errorf("observe l2: histogram %q bucket bounds not ascending at %q", family.Name, sample.Line)
				} else {
					previousBound = bound
				}
			}
			index++
		}
		if !sawInf {
			t.Errorf("observe l2: histogram %q series lacks +Inf bucket", family.Name)
		}
		if index >= len(family.Samples) || family.Samples[index].Name != family.Name+"_sum" {
			t.Fatalf("observe l2: histogram %q series lacks _sum after buckets", family.Name)
		}
		if sumBase := observeMetricsLabelsWithout(family.Samples[index].Labels, "le"); !observeMetricsSameLabels(base, sumBase) {
			t.Errorf("observe l2: histogram %q _sum labels %v, want %v", family.Name, sumBase, base)
		}
		index++
		if index >= len(family.Samples) || family.Samples[index].Name != family.Name+"_count" {
			t.Fatalf("observe l2: histogram %q series lacks _count after _sum", family.Name)
		}
		if countBase := observeMetricsLabelsWithout(family.Samples[index].Labels, "le"); !observeMetricsSameLabels(base, countBase) {
			t.Errorf("observe l2: histogram %q _count labels %v, want %v", family.Name, countBase, base)
		}
		index++
		previousBase = base
	}
}

func observeMetricsKeysSorted(keys []string) bool {
	for index := 1; index < len(keys); index++ {
		if keys[index-1] >= keys[index] {
			return false
		}
	}
	return true
}

func observeMetricsCompareLabels(a, b map[string]string) int {
	aKeys := observeMetricsSortedKeys(a)
	bKeys := observeMetricsSortedKeys(b)
	for index := 0; index < len(aKeys) && index < len(bKeys); index++ {
		if aKeys[index] != bKeys[index] {
			if aKeys[index] < bKeys[index] {
				return -1
			}
			return 1
		}
		if a[aKeys[index]] < b[bKeys[index]] {
			return -1
		}
		if a[aKeys[index]] > b[bKeys[index]] {
			return 1
		}
	}
	switch {
	case len(aKeys) < len(bKeys):
		return -1
	case len(aKeys) > len(bKeys):
		return 1
	default:
		return 0
	}
}

func observeMetricsSortedKeys(labels map[string]string) []string {
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	for index := 1; index < len(keys); index++ {
		for current := index; current > 0 && keys[current-1] > keys[current]; current-- {
			keys[current-1], keys[current] = keys[current], keys[current-1]
		}
	}
	return keys
}

func observeMetricsLabelsWithout(labels map[string]string, omitted string) map[string]string {
	out := make(map[string]string, len(labels))
	for key, value := range labels {
		if key == omitted {
			continue
		}
		out[key] = value
	}
	return out
}

func observeMetricsSameLabels(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func (d *observeMetricsDocument) scalar(t testing.TB, name string, labels map[string]string) observeMetricsSample {
	t.Helper()
	family, ok := d.ByName[name]
	if !ok {
		t.Fatalf("observe l2: metrics output lacks family %q; body:\n%s", name, d.Body)
	}
	var matches []observeMetricsSample
	for _, sample := range family.Samples {
		if sample.Name != name {
			continue
		}
		if observeMetricsSameLabels(sample.Labels, labels) {
			matches = append(matches, sample)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("observe l2: metric %s%v has %d samples, want 1; body:\n%s", name, labels, len(matches), d.Body)
	}
	return matches[0]
}

func (d *observeMetricsDocument) findScalars(name string, labels map[string]string) []observeMetricsSample {
	family, ok := d.ByName[name]
	if !ok {
		return nil
	}
	var matches []observeMetricsSample
	for _, sample := range family.Samples {
		if sample.Name != name {
			continue
		}
		matched := true
		for key, value := range labels {
			if sample.Labels[key] != value {
				matched = false
				break
			}
		}
		if matched {
			matches = append(matches, sample)
		}
	}
	return matches
}

func (d *observeMetricsDocument) histogram(t testing.TB, name string, baseLabels map[string]string) observeMetricsHistogram {
	t.Helper()
	family, ok := d.ByName[name]
	if !ok {
		t.Fatalf("observe l2: metrics output lacks histogram family %q; body:\n%s", name, d.Body)
	}
	if family.Type != "histogram" {
		t.Fatalf("observe l2: metric %q TYPE = %q, want histogram", name, family.Type)
	}
	result := observeMetricsHistogram{BaseLabels: baseLabels}
	var sumSeen, countSeen, infSeen bool
	var infCount uint64
	for _, sample := range family.Samples {
		if !observeMetricsSameLabels(observeMetricsLabelsWithout(sample.Labels, "le"), baseLabels) {
			continue
		}
		switch sample.Name {
		case name + "_bucket":
			rawLE, has := sample.Labels["le"]
			if !has {
				t.Fatalf("observe l2: histogram %s%v bucket lacks le: %q", name, baseLabels, sample.Line)
			}
			if rawLE == "+Inf" {
				infCount = uint64(sample.Value)
				infSeen = true
				continue
			}
			bound, err := strconv.ParseFloat(rawLE, 64)
			if err != nil {
				t.Fatalf("observe l2: histogram %s%v bucket le %q is not numeric", name, baseLabels, rawLE)
			}
			result.Bounds = append(result.Bounds, bound)
			result.Counts = append(result.Counts, uint64(sample.Value))
		case name + "_sum":
			result.Sum = sample.Value
			sumSeen = true
		case name + "_count":
			result.Count = uint64(sample.Value)
			countSeen = true
		}
	}
	if !countSeen || !sumSeen {
		t.Fatalf("observe l2: histogram %s%v lacks sum/count; body:\n%s", name, baseLabels, d.Body)
	}
	if !infSeen {
		t.Fatalf("observe l2: histogram %s%v lacks +Inf bucket; body:\n%s", name, baseLabels, d.Body)
	}
	if infCount != result.Count {
		t.Errorf("observe l2: histogram %s%v +Inf bucket = %d, want count %d",
			name, baseLabels, infCount, result.Count)
	}
	if len(result.Counts) == 0 {
		t.Fatalf("observe l2: histogram %s%v has no finite buckets; body:\n%s", name, baseLabels, d.Body)
	}
	for index, count := range result.Counts {
		if count > infCount {
			t.Errorf("observe l2: histogram %s%v finite bucket count %d exceeds +Inf count %d: %v",
				name, baseLabels, count, infCount, result.Counts)
			break
		}
		if index > 0 && count < result.Counts[index-1] {
			t.Errorf("observe l2: histogram %s%v counts are not cumulative: %v", name, baseLabels, result.Counts)
			break
		}
	}
	return result
}

func requireObserveMetricsLabels(t testing.TB, sample observeMetricsSample, want map[string]string) {
	t.Helper()
	if !observeMetricsSameLabels(sample.Labels, want) {
		t.Errorf("observe l2: metric %q labels = %v, want %v", sample.Name, sample.Labels, want)
	}
}

func requireObserveMetricsFloat(t testing.TB, sample observeMetricsSample, want float64) {
	t.Helper()
	if math.IsNaN(want) || math.IsNaN(sample.Value) || math.Abs(sample.Value-want) > 1e-9 {
		t.Errorf("observe l2: metric %q value = %v, want %v", sample.Name, sample.Value, want)
	}
}

func observeMetricsProjectLabels(doc *observeMetricsDocument) map[string]struct{} {
	out := make(map[string]struct{})
	for _, family := range doc.Families {
		for _, sample := range family.Samples {
			if project, ok := sample.Labels["project"]; ok {
				out[project] = struct{}{}
			}
		}
	}
	return out
}

// observeMetricsStableBody removes families that each scrape updates through
// the observe middleware's own request accounting.
func observeMetricsStableBody(t testing.TB, doc *observeMetricsDocument) string {
	t.Helper()
	unstable := map[string]bool{
		"devflow_observe_requests_total":     true,
		"devflow_operation_duration_seconds": true,
		"devflow_events_wait_seconds":        true,
	}
	var b strings.Builder
	for _, family := range doc.Families {
		if unstable[family.Name] {
			continue
		}
		b.WriteString("# HELP ")
		b.WriteString(family.Name)
		b.WriteByte(' ')
		b.WriteString(family.Help)
		b.WriteByte('\n')
		b.WriteString("# TYPE ")
		b.WriteString(family.Name)
		b.WriteByte(' ')
		b.WriteString(family.Type)
		b.WriteByte('\n')
		for _, sample := range family.Samples {
			b.WriteString(sample.Line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
