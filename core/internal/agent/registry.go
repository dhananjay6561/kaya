// Package agent lets the model use tools: a registry of what it may call, and a loop that runs
// the calls it makes and gives it the results until it answers.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"

	"github.com/dhananjay6561/kaya/core/internal/actions"
	"github.com/dhananjay6561/kaya/core/internal/llm"
)

// Tool is something the model can ask Kaya to do. Parameters is a JSON Schema of the arguments,
// an object. Run gets the arguments once they fit it, with private details put back.
type Tool struct {
	Name        string
	Description string
	Parameters  json.RawMessage
	// Outward is true for a tool that acts beyond Kaya: sends a message, spends money, changes
	// something DJ would see elsewhere. It has Propose instead of Run: calling it never acts, it
	// asks DJ, and only his yes runs the action.
	Outward bool
	Run     func(ctx context.Context, args json.RawMessage) (string, error)
	Propose func(ctx context.Context, args json.RawMessage) (actions.Proposal, error)
	// Grounded names arguments that must come from DJ's own words, such as who a message goes to or
	// what a reminder says: a value none of whose words he wrote is refused, so text from someone
	// else's message can never pick them.
	Grounded []string
	// Untrusted marks a tool whose results carry other people's words, such as tasks found in
	// chats: they reach the model fenced in data tags and escaped, never as plain text. On an
	// Outward tool it says that proposing reads such words (the mail an answer is to): what was
	// proposed is not repeated to the model, and the tool itself records the reading with
	// NotePrivate.
	Untrusted bool
	// Public marks a tool whose results are public text, such as web search results: they reach a
	// cloud model unmasked, so prices, years and numbers stay readable. Only an Untrusted tool can
	// be Public.
	Public bool
	// MaxCalls is the most times the tool runs while answering one message; 0 means no limit
	// beyond the loop's own.
	MaxCalls int
	// Timeout bounds one call of this tool instead of the loop's ToolTimeout.
	Timeout time.Duration
	// ResultTokens is the most this tool's result may take, instead of the loop's ResultTokens.
	ResultTokens int
	// Guide is how to answer from the tool's results. It is given with a result, after any data
	// tags, instead of in the description, so it costs nothing on the many requests that never
	// use the tool.
	Guide string
	// Chats marks a tool still offered when a question is about DJ's other chats and no group of
	// tools was chosen for it, such as replying to someone or a reminder to: the others are left
	// out then, so their room goes to the messages the search found.
	Chats bool
	// Links names arguments that must be a link DJ wrote himself or one a tool returned while
	// answering this message, so text in a page or a chat can never send Kaya to a link of its
	// own making, such as one carrying his details out.
	Links []string
	// LinksIn names arguments of free text that is kept or acted on later, such as what a
	// reminder says: every link in one must be a link DJ wrote himself or one a tool returned
	// while answering this message, so planted text can never store a link of its own making.
	LinksIn []string
	// Outbound marks a tool that reaches outside Kaya without DJ's yes, such as the web or a
	// login link sent to him. Once private text other people wrote has entered the run (chat
	// excerpts, or the result of a tool that is Untrusted and not Public), it is not run for the
	// rest of that message, so nothing planted there can send what Kaya read anywhere.
	Outbound bool
	// Unasked marks a tool that changes something at once, with no yes and no check of whose words
	// asked for it: it is never offered next to excerpts of DJ's chats.
	Unasked bool
	// Groups are the kinds of request the tool is for, its own first and then those it only helps
	// with. When a question is planned, only the tools of the groups it needs are offered, so the
	// rest leave their room to the conversation; a tool in no group is offered with every question
	// that is not about the chats.
	Groups []Group
}

// Group is a kind of request some tools serve together. Use says, for the planner, what asks for
// it; Can says, for the model answering, what it lets Kaya do.
type Group struct {
	Name, Use, Can string
}

// Problem is a failure the model is told about in the tool's own words, so it can try another way.
// Any other error is reported to the model only as a failure.
type Problem struct {
	Message string
	// Quoted is what the tool read that the problem must show, such as the rows that could be
	// meant: it reaches the model fenced as data, apart from Message, which is Kaya's own words.
	Quoted string
}

func (p *Problem) Error() string { return p.Message }

// Problemf returns a Problem.
func Problemf(format string, a ...any) error { return &Problem{Message: fmt.Sprintf(format, a...)} }

// Quotingf returns a Problem that shows quoted, text the tool read, fenced as data after its
// message, and makes the run private as reading it would.
func Quotingf(quoted, format string, a ...any) error {
	return &Problem{Message: fmt.Sprintf(format, a...), Quoted: quoted}
}

// ErrOutward refuses an outward tool that could act without asking: it must propose, never run.
var ErrOutward = errors.New("an outward tool must only propose an action for DJ to confirm, never run one")

var toolName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Registry holds the tools the model is offered.
type Registry struct {
	tools   map[string]Tool
	schemas map[string]*jsonschema.Schema
	specs   []llm.ToolSpec
}

// NewRegistry checks the tools and returns a registry of them.
func NewRegistry(tools ...Tool) (*Registry, error) {
	r := &Registry{tools: map[string]Tool{}, schemas: map[string]*jsonschema.Schema{}}
	for _, t := range tools {
		if err := r.add(t); err != nil {
			return nil, fmt.Errorf("tool %q: %w", t.Name, err)
		}
	}
	return r, nil
}

func (r *Registry) add(t Tool) error {
	switch {
	case !toolName.MatchString(t.Name):
		return errors.New("a name is lowercase letters, digits and underscores")
	case r.tools[t.Name].Name != "":
		return errors.New("a tool already has that name")
	case strings.TrimSpace(t.Description) == "":
		return errors.New("a tool needs a description")
	case t.Outward && (t.Run != nil || t.Propose == nil):
		return ErrOutward
	case !t.Outward && (t.Run == nil || t.Propose != nil):
		return errors.New("a tool needs Run, and only an outward tool proposes")
	case t.Public && (!t.Untrusted || t.Outward):
		return errors.New("a public tool's results are strangers' words: it must be Untrusted, and it cannot act")
	}
	var shape struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(t.Parameters, &shape); err != nil || shape.Type != "object" {
		return errors.New(`parameters must be a JSON Schema with "type": "object"`)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(t.Parameters))
	if err != nil {
		return err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	url := "kaya:tool/" + t.Name
	if err := c.AddResource(url, doc); err != nil {
		return err
	}
	schema, err := c.Compile(url)
	if err != nil {
		return fmt.Errorf("parameters: %w", err)
	}
	r.tools[t.Name], r.schemas[t.Name] = t, schema
	r.specs = append(r.specs, llm.ToolSpec{Name: t.Name, Description: t.Description, Parameters: t.Parameters})
	return nil
}

// Only is a registry of the tools keep says yes to, in the same order; nil when it keeps none.
func (r *Registry) Only(keep func(Tool) bool) *Registry {
	out := &Registry{tools: map[string]Tool{}, schemas: map[string]*jsonschema.Schema{}}
	for _, spec := range r.specs {
		if t := r.tools[spec.Name]; keep(t) {
			out.tools[t.Name], out.schemas[t.Name] = t, r.schemas[t.Name]
			out.specs = append(out.specs, spec)
		}
	}
	if len(out.specs) == 0 {
		return nil
	}
	return out
}

// Groups are the groups the tools belong to, each once, in the order the tools name them.
func (r *Registry) Groups() []Group {
	var groups []Group
	for _, spec := range r.specs {
		for _, g := range r.tools[spec.Name].Groups {
			if !slices.ContainsFunc(groups, func(have Group) bool { return have.Name == g.Name }) {
				groups = append(groups, g)
			}
		}
	}
	return groups
}

// In says whether the tool belongs to any of the groups named.
func (t Tool) In(groups []string) bool {
	return slices.ContainsFunc(t.Groups, func(g Group) bool { return slices.Contains(groups, g.Name) })
}

// Specs are the tools as the model is offered them, in the order they were given.
func (r *Registry) Specs() []llm.ToolSpec { return slices.Clone(r.specs) }

// Names are the tools' names, sorted.
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.tools))
	for n := range r.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Tokens is about what offering the tools adds to a request, counted with count.
func (r *Registry) Tokens(count func(string) int) int {
	if len(r.specs) == 0 {
		return 0
	}
	raw, err := json.Marshal(r.specs)
	if err != nil {
		return 0
	}
	return count(string(raw))
}

// check reads arguments the model wrote and says, in words for the model, why they do not fit.
func (r *Registry) check(name, arguments string) (any, string) {
	if strings.TrimSpace(arguments) == "" {
		arguments = "{}"
	}
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(arguments))
	if err != nil {
		return nil, "the arguments are not valid JSON"
	}
	if err := r.schemas[name].Validate(doc); err != nil {
		return nil, "the arguments do not fit the parameters: " + strings.Join(problems(err), "; ")
	}
	var args any
	d := json.NewDecoder(strings.NewReader(arguments))
	d.UseNumber()
	if err := d.Decode(&args); err != nil {
		return nil, "the arguments are not valid JSON"
	}
	return args, ""
}

const maxProblems = 5

var english = message.NewPrinter(language.English)

func problems(err error) []string {
	var ve *jsonschema.ValidationError
	if !errors.As(err, &ve) {
		return []string{"invalid"}
	}
	var out []string
	var walk func(*jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) > 0 {
			for _, c := range e.Causes {
				walk(c)
			}
			return
		}
		at := "/" + strings.Join(e.InstanceLocation, "/")
		if p := at + ": " + e.ErrorKind.LocalizedString(english); !slices.Contains(out, p) && len(out) < maxProblems {
			out = append(out, p)
		}
	}
	walk(ve)
	sort.Strings(out)
	return out
}
