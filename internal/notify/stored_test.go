package notify

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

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

	short := "第一行\n第二行"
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

	chinese := strings.Repeat("中", 3000)
	budget := maxTextBytes - len(omissionMark)
	runes := budget / len("中")
	wantChinese := strings.Repeat("中", runes) + omissionMark
	got := truncateText(chinese)
	if got != wantChinese {
		t.Errorf("truncateText(overlong Chinese line) = %q, want %q", got, wantChinese)
	}
	if len(got) > maxTextBytes {
		t.Errorf("truncated Chinese body is %d bytes, want at most %d", len(got), maxTextBytes)
	}
	if !utf8.ValidString(got) {
		t.Errorf("truncated Chinese body is not valid UTF-8")
	}
	if (runes+1)*len("中") <= budget {
		t.Errorf("truncateText dropped more characters than needed: kept %d runes with budget %d bytes", runes, budget)
	}
}

// TestTruncateFirstLineOverWithMoreLines checks that an overlong first line
// keeps the omission count for the following lines and still fits in 8 KiB.
func TestTruncateFirstLineOverWithMoreLines(t *testing.T) {
	t.Parallel()
	first := strings.Repeat("a", maxTextBytes+500)
	text := first + "\nsecond\nthird"
	tail := "\n还有 2 行没有列出"
	budget := maxTextBytes - len(omissionMark) - len(tail)
	want := strings.Repeat("a", budget) + omissionMark + tail
	got := truncateText(text)
	if got != want {
		t.Errorf("truncateText(overlong first line with more lines) length = %d, want %d", len(got), len(want))
	}
	if len(got) != maxTextBytes {
		t.Errorf("truncated body is %d bytes, want %d", len(got), maxTextBytes)
	}

	chinese := strings.Repeat("中", 3000) + "\n下一行"
	tailChinese := "\n还有 1 行没有列出"
	budgetChinese := maxTextBytes - len(omissionMark) - len(tailChinese)
	runes := budgetChinese / len("中")
	wantChinese := strings.Repeat("中", runes) + omissionMark + tailChinese
	gotChinese := truncateText(chinese)
	if gotChinese != wantChinese {
		t.Errorf("truncateText(overlong Chinese first line with more lines) length = %d, want %d", len(gotChinese), len(wantChinese))
	}
	if len(gotChinese) > maxTextBytes || !utf8.ValidString(gotChinese) {
		t.Errorf("truncated Chinese body has %d bytes and valid UTF-8 = %v", len(gotChinese), utf8.ValidString(gotChinese))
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
	want := strings.Join(lines[:8], "\n") + "\n还有 1 行没有列出"
	if got := truncateText(text); got != want {
		t.Errorf("truncateText(9 lines) length = %d, want %d", len(got), len(want))
	}

	many := make([]string, 20)
	for i := range many {
		many[i] = strings.Repeat("a", 1000)
	}
	textMany := strings.Join(many, "\n")
	wantMany := strings.Join(many[:8], "\n") + "\n还有 12 行没有列出"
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
	last := "还有 1 行没有列出"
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
	wantOver := line1 + "\n还有 2 行没有列出"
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
	tail := "\n还有 1 行没有列出"
	budget := maxTextBytes - len(omissionMark) - len(tail)
	want := strings.Repeat("a", budget) + omissionMark + tail
	if len(want) != maxTextBytes {
		t.Fatalf("expected body is %d bytes, want %d", len(want), maxTextBytes)
	}
	if got := truncateText(text); got != want {
		t.Errorf("truncateText(first line without room for omission) = %q, want %q", got, want)
	}
}

// TestTruncateChineseLines checks whole-line truncation of multi-byte lines.
func TestTruncateChineseLines(t *testing.T) {
	t.Parallel()
	line := strings.Repeat("中", 700)
	lines := make([]string, 5)
	for i := range lines {
		lines[i] = line
	}
	text := strings.Join(lines, "\n")
	want := strings.Join(lines[:3], "\n") + "\n还有 2 行没有列出"
	got := truncateText(text)
	if got != want {
		t.Errorf("truncateText(Chinese lines) length = %d, want %d", len(got), len(want))
	}
	if len(got) > maxTextBytes || !utf8.ValidString(got) {
		t.Errorf("truncated Chinese lines have %d bytes and valid UTF-8 = %v", len(got), utf8.ValidString(got))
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
	want := strings.Join(lines[:8], "\n") + "\n还有 1 行没有列出"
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
	want := strings.Join(lines[:kept], "\n") + "\n还有 19915 行没有列出"
	if got != want {
		t.Errorf("truncateText(20000 lines) length = %d, want %d", len(got), len(want))
	}
	if elapsed > time.Second {
		t.Errorf("truncateText(20000 lines) took %v, want under 1s", elapsed)
	}
}
