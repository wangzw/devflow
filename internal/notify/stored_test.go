package notify

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// TestStoredEncodeMetadata checks internal metadata is included in stored
// data only when set, leaving the zero-metadata JSON unchanged.
func TestStoredEncodeMetadata(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		meta storedMetadata
		want string
	}{
		{
			name: "zero metadata",
			want: `{"project":"example/app"}`,
		},
		{
			name: "delayed",
			meta: storedMetadata{Delayed: true},
			want: `{"project":"example/app","delayed":true}`,
		},
		{
			name: "train without segment",
			meta: storedMetadata{Train: &storedTrainMetadata{Target: "main", EventID: 5}},
			want: `{"project":"example/app","train":{"target":"main","event_id":5}}`,
		},
		{
			name: "train with segment and delayed",
			meta: storedMetadata{
				Train:   &storedTrainMetadata{Target: "main", EventID: 5, SegmentID: 9},
				Delayed: true,
			},
			want: `{"project":"example/app","train":{"target":"main","event_id":5,"segment_id":9},"delayed":true}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := encodeStoredData("example/app", nil, nil, tc.meta)
			if err != nil {
				t.Fatalf("encodeStoredData: %v", err)
			}
			if got != tc.want {
				t.Errorf("encodeStoredData = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestTruncateKeepsTextWithinLimit checks that bodies of at most 8 KiB are
// stored unchanged.
func TestTruncateKeepsTextWithinLimit(t *testing.T) {
	t.Parallel()
	exactly := strings.Repeat("a", maxTextBytes)
	if got := truncateText(exactly); got != exactly {
		t.Errorf("truncateText changed a body of exactly 8 KiB: len = %d, want %d", len(got), maxTextBytes)
	}

	multi := strings.Repeat("a", 4095) + "\n" + strings.Repeat("b", 4096)
	if len(multi) != maxTextBytes {
		t.Fatalf("multi-line body is %d bytes, want %d", len(multi), maxTextBytes)
	}
	if got := truncateText(multi); got != multi {
		t.Errorf("truncateText changed a multi-line body of exactly 8 KiB")
	}

	short := "first line\nsecond line"
	if got := truncateText(short); got != short {
		t.Errorf("truncateText changed a short body: got %q", got)
	}
}

// TestTruncateFirstLineOverLimit checks that a first line longer than 8 KiB is
// cut at a character boundary with an ellipsis, and gets no omission line when
// there are no more lines.
func TestTruncateFirstLineOverLimit(t *testing.T) {
	t.Parallel()
	ascii := strings.Repeat("a", maxTextBytes+100)
	wantASCII := strings.Repeat("a", maxTextBytes-len(omissionMark)) + omissionMark
	if got := truncateText(ascii); got != wantASCII {
		t.Errorf("truncateText(first line over limit) = %q, want %q", got[:min(len(got), 40)], wantASCII[:40])
	}
	if len(wantASCII) != maxTextBytes {
		t.Fatalf("expected body is %d bytes, want %d", len(wantASCII), maxTextBytes)
	}
	if strings.Contains(wantASCII, "\n") {
		t.Error("single overlong line gained an omission line")
	}

	multibyte := strings.Repeat("\u20ac", 3000)
	budget := maxTextBytes - len(omissionMark)
	runes := budget / len("\u20ac")
	wantMultibyte := strings.Repeat("\u20ac", runes) + omissionMark
	got := truncateText(multibyte)
	if got != wantMultibyte {
		t.Errorf("truncateText(overlong multi-byte line) = %q, want %q", got, wantMultibyte)
	}
	if len(got) > maxTextBytes {
		t.Errorf("truncated multi-byte body is %d bytes, want at most %d", len(got), maxTextBytes)
	}
	if !utf8.ValidString(got) {
		t.Errorf("truncated multi-byte body is not valid UTF-8")
	}
	if (runes+1)*len("\u20ac") <= budget {
		t.Errorf("truncateText dropped more characters than needed: kept %d runes with budget %d bytes", runes, budget)
	}

	literalInput := strings.Repeat("a", maxTextBytes+10)
	wantLiteral := strings.Repeat("a", maxTextBytes-3) + "..."
	if got := truncateText(literalInput); got != wantLiteral {
		t.Errorf("truncateText(first line over limit) = %q, want literal ellipsis %q", got[:min(len(got), 40)], wantLiteral[:40])
	}
}

// TestTruncateFirstLineOverWithMoreLines checks that an overlong first line
// keeps the omission count for the following lines and still fits in 8 KiB.
func TestTruncateFirstLineOverWithMoreLines(t *testing.T) {
	t.Parallel()
	first := strings.Repeat("a", maxTextBytes+500)
	text := first + "\nsecond\nthird"
	tail := "\n2 more lines omitted"
	budget := maxTextBytes - len(omissionMark) - len(tail)
	want := strings.Repeat("a", budget) + omissionMark + tail
	got := truncateText(text)
	if got != want {
		t.Errorf("truncateText(overlong first line with more lines) length = %d, want %d", len(got), len(want))
	}
	if len(got) != maxTextBytes {
		t.Errorf("truncated body is %d bytes, want %d", len(got), maxTextBytes)
	}

	multibyte := strings.Repeat("\u20ac", 3000) + "\nnext line"
	tailMultibyte := "\n1 more line omitted"
	budgetMultibyte := maxTextBytes - len(omissionMark) - len(tailMultibyte)
	runes := budgetMultibyte / len("\u20ac")
	wantMultibyte := strings.Repeat("\u20ac", runes) + omissionMark + tailMultibyte
	gotMultibyte := truncateText(multibyte)
	if gotMultibyte != wantMultibyte {
		t.Errorf("truncateText(overlong multi-byte first line with more lines) length = %d, want %d", len(gotMultibyte), len(wantMultibyte))
	}
	if len(gotMultibyte) > maxTextBytes || !utf8.ValidString(gotMultibyte) {
		t.Errorf("truncated multi-byte body has %d bytes and valid UTF-8 = %v", len(gotMultibyte), utf8.ValidString(gotMultibyte))
	}
}

// TestTruncateWholeLines checks that truncation keeps the greatest number of
// whole lines that fit with the omission line.
func TestTruncateWholeLines(t *testing.T) {
	t.Parallel()
	lines := make([]string, 9)
	for i := range lines {
		lines[i] = strings.Repeat("a", 1000)
	}
	text := strings.Join(lines, "\n")
	want := strings.Join(lines[:8], "\n") + "\n1 more line omitted"
	if got := truncateText(text); got != want {
		t.Errorf("truncateText(9 lines) length = %d, want %d", len(got), len(want))
	}

	many := make([]string, 20)
	for i := range many {
		many[i] = strings.Repeat("a", 1000)
	}
	textMany := strings.Join(many, "\n")
	wantMany := strings.Join(many[:8], "\n") + "\n12 more lines omitted"
	if got := truncateText(textMany); got != wantMany {
		t.Errorf("truncateText(20 lines) length = %d, want %d", len(got), len(wantMany))
	}
	if len(wantMany) > maxTextBytes {
		t.Errorf("expected body is %d bytes, want at most %d", len(wantMany), maxTextBytes)
	}
}

// TestTruncateFillsExactlyEightKiB checks the boundary where retained lines
// plus the omission line exactly fill 8 KiB, and one byte more.
func TestTruncateFillsExactlyEightKiB(t *testing.T) {
	t.Parallel()
	last := "1 more line omitted"
	line1 := strings.Repeat("a", 4000)
	line2 := strings.Repeat("b", maxTextBytes-len(line1)-2-len(last))
	line3 := strings.Repeat("c", 100)
	text := line1 + "\n" + line2 + "\n" + line3
	want := line1 + "\n" + line2 + "\n" + last
	if len(want) != maxTextBytes {
		t.Fatalf("expected body is %d bytes, want %d", len(want), maxTextBytes)
	}
	if got := truncateText(text); got != want {
		t.Errorf("truncateText(exact fit) length = %d, want %d", len(got), len(want))
	}

	textOver := line1 + "\n" + line2 + "b" + "\n" + line3
	wantOver := line1 + "\n2 more lines omitted"
	if got := truncateText(textOver); got != wantOver {
		t.Errorf("truncateText(one byte over) length = %d, want %d", len(got), len(wantOver))
	}
	if len(wantOver) > maxTextBytes {
		t.Errorf("expected body is %d bytes, want at most %d", len(wantOver), maxTextBytes)
	}
}

// TestTruncateFirstLineWithoutRoomForOmission checks that a first line at most
// 8 KiB that leaves no room for the omission line is cut at a character boundary.
func TestTruncateFirstLineWithoutRoomForOmission(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("a", 8190) + "\nbbbbb"
	tail := "\n1 more line omitted"
	budget := maxTextBytes - len(omissionMark) - len(tail)
	want := strings.Repeat("a", budget) + omissionMark + tail
	if len(want) != maxTextBytes {
		t.Fatalf("expected body is %d bytes, want %d", len(want), maxTextBytes)
	}
	if got := truncateText(text); got != want {
		t.Errorf("truncateText(first line without room for omission) = %q, want %q", got, want)
	}
}

// TestTruncateMultibyteLines checks whole-line truncation of multi-byte lines.
func TestTruncateMultibyteLines(t *testing.T) {
	t.Parallel()
	line := strings.Repeat("\u20ac", 700)
	lines := make([]string, 5)
	for i := range lines {
		lines[i] = line
	}
	text := strings.Join(lines, "\n")
	want := strings.Join(lines[:3], "\n") + "\n2 more lines omitted"
	got := truncateText(text)
	if got != want {
		t.Errorf("truncateText(multi-byte lines) length = %d, want %d", len(got), len(want))
	}
	if len(got) > maxTextBytes || !utf8.ValidString(got) {
		t.Errorf("truncated multi-byte lines have %d bytes and valid UTF-8 = %v", len(got), utf8.ValidString(got))
	}
}

// TestTruncateTrailingNewline checks that a terminating newline does not add
// an empty line to the omission count.
func TestTruncateTrailingNewline(t *testing.T) {
	t.Parallel()
	lines := make([]string, 9)
	for i := range lines {
		lines[i] = strings.Repeat("a", 1000)
	}
	text := strings.Join(lines, "\n") + "\n"
	want := strings.Join(lines[:8], "\n") + "\n1 more line omitted"
	if got := truncateText(text); got != want {
		t.Errorf("truncateText(trailing newline) length = %d, want %d", len(got), len(want))
	}
}

// TestTruncateFinalNewlineFits checks that lines that fit without a final
// newline are all returned without an omission line or ellipsis.
func TestTruncateFinalNewlineFits(t *testing.T) {
	t.Parallel()
	twoLines := strings.Repeat("a", 4095) + "\n" + strings.Repeat("b", 4096)
	if got := truncateText(twoLines + "\n"); got != twoLines {
		t.Errorf("truncateText(4095 + newline + 4096 + newline) length = %d, want %d", len(got), len(twoLines))
	}

	oneLine := strings.Repeat("a", maxTextBytes)
	if got := truncateText(oneLine + "\n"); got != oneLine {
		t.Errorf("truncateText(8192 + newline) changed the line: length = %d, want %d", len(got), len(oneLine))
	}
}

// TestTruncateManyLinesIsLinear checks that truncation stays fast on twenty
// thousand lines and keeps the whole-line rule.
func TestTruncateManyLinesIsLinear(t *testing.T) {
	t.Parallel()
	lines := make([]string, 20000)
	for i := range lines {
		lines[i] = strings.Repeat("a", 95)
	}
	text := strings.Join(lines, "\n")
	start := time.Now()
	got := truncateText(text)
	elapsed := time.Since(start)
	const kept = 85
	want := strings.Join(lines[:kept], "\n") + "\n19915 more lines omitted"
	if got != want {
		t.Errorf("truncateText(20000 lines) length = %d, want %d", len(got), len(want))
	}
	if elapsed > time.Second {
		t.Errorf("truncateText(20000 lines) took %v, want under 1s", elapsed)
	}
}
