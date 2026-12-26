// Package mdtext checks and renders the Markdown text that sessions write to the ledger, using the CommonMark core of goldmark.
package mdtext

// Kind is the class of a text field.
type Kind int

const (
	// Block fields hold paragraphs, lists, blockquotes and code blocks.
	Block Kind = iota + 1
	// Inline fields hold one line of inline Markdown.
	Inline
	// Plain fields hold one line of text that is not parsed as Markdown.
	Plain
)

// Limits shared by every block field, in Unicode characters except MaxListItems and MaxListDepth.
const (
	MaxParagraph = 400
	MaxListItem  = 300
	MaxListItems = 10
	MaxCodeBlock = 400
	MaxListDepth = 2
)

// Spec is the class and total length limit of one text field.
type Spec struct {
	kind Kind
	max  int
}

// Kind returns the class of the field.
func (s Spec) Kind() Kind { return s.kind }

// Max returns the most Unicode characters the whole value may hold.
func (s Spec) Max() int { return s.max }

// Specs of the ledger text fields, named after the field; DecisionReason is a decision's reason, EventReason an event's reason,
// WaitReason a wait's reason, DismissReason the reason given to reconcile.dismiss and Title an item title.
var (
	Context        = Spec{kind: Block, max: 1500}
	Recommendation = Spec{kind: Block, max: 600}
	Resolution     = Spec{kind: Block, max: 1000}
	Choice         = Spec{kind: Block, max: 1000}
	DecisionReason = Spec{kind: Block, max: 800}
	Note           = Spec{kind: Block, max: 1500}

	Question      = Spec{kind: Inline, max: 200}
	Option        = Spec{kind: Inline, max: 120}
	EventReason   = Spec{kind: Inline, max: 200}
	WaitReason    = Spec{kind: Inline, max: 200}
	DismissReason = Spec{kind: Inline, max: 400}
	Undo          = Spec{kind: Inline, max: 200}
	Why           = Spec{kind: Inline, max: 300}

	Title = Spec{kind: Plain, max: 80}
)

// Check reports whether src is written the way the field allows and within its limits. It returns nil for blank text and
// otherwise an apperr.InvalidArgument error whose detail starts with path and a colon and names the first problem found.
func (s Spec) Check(path, src string) error {
	return s.check(path, src, true)
}

// CheckStructure applies the element rules of Check without any length or count limit.
func (s Spec) CheckStructure(path, src string) error {
	return s.check(path, src, false)
}
