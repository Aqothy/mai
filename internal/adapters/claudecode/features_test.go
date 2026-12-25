package claudecode_test

import (
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
)

//go:embed features.txt
var features string

// TestFeatures compares the list with the types of the Agent SDK made for the installed Claude Code: all that it
// declares Claude Code to write, and the requests that either side sends.
func TestFeatures(t *testing.T) {
	published, err := messages(adaptertest.Published(t, "claude.d.ts"), "StdoutMessage")
	if err != nil {
		t.Fatal(err)
	}
	if err := adaptertest.Features(features, published); err != nil {
		t.Error(err)
	}
}

func TestMessages(t *testing.T) {
	const types = `
/** One; of { these */
export declare type Out = sdk.A | (B | C) | Request;
declare type A = { type: 'a'; /* subtype: 'no'; */ note: { type: 'inner'; subtype: 'inner' }; };
type B = {
    /** it's */
    type: 'b';
    subtype: 'x' | 'y';
    text: 'subtype: "z"; }' | "}";
};
declare type C = {
    // it's {
    type: 'c';
};
declare type Request = { type: 'req'; id: string; request: Inner };
declare type Inner = One | { subtype: 'two' };
declare type One = { subtype: 'one'; n: Record<string, { a: 1 }> };
`
	got, err := messages(types, "Out")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b/x", "b/y", "c", "req/one", "req/two"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, unknown := range []string{
		"type Out = Gone;",
		"type Out = { type: 'a'; subtype: string };",
		"type Out = { text: 'a' };",
		"type Out = { type: string };",
		"type Out = { type: 'a' } & { more: 1 };",
		"type Out = { type: 'a'; request: Gone };",
		"type Out = Out | { type: 'a' };",
		"type Out = { type: 'a' ",
		"type Out = { type: 'a'; subtype?: 'x' | 'y' };",
		"type Out = { type: 'a'; readonly subtype: 'x' };",
		"type Out = { type: 'a'; 'subtype': 'x' };",
		"type Out = { type: 'a'; text: string\n subtype: 'x' };",
		"type Out = { type: 'a'; subtype: 'x' & string };",
		"type Out = n.A | A; type A = { type: 'a' }; declare namespace n { type A = { type: 'b' }; }",
	} {
		if got, err := messages(unknown, "Out"); err == nil {
			t.Errorf("%s: got %q, want an error", unknown, got)
		}
	}
}

// token is a comment, a string, a name (with its namespace) or any other character.
var token = regexp.MustCompile("(?s)/\\*.*?\\*/|//[^\n]*|'(?:[^'\\\\]|\\\\.)*'|\"(?:[^\"\\\\]|\\\\.)*\"|[\\w$.]+|\\S")

// messages names every message that a type of a TypeScript declaration file can be: its type, with its subtype after
// a slash. It knows only what the SDK's messages are made of (unions, names and object types), and fails on the rest.
func messages(source, root string) ([]string, error) {
	tokens := token.FindAllString(source, -1)
	tokens = slices.DeleteFunc(tokens, func(t string) bool { return strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "//") })
	types := map[string][]string{}
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i] != "type" || tokens[i+2] != "=" {
			continue
		}
		name := tokens[i+1]
		if types[name] != nil {
			return nil, fmt.Errorf("there are two types %s", name) // in different namespaces, which aren't told apart
		}
		types[name] = split(tokens[i+3:], ";")[0]
	}
	return named(types, []string{root}, nil)
}

// named is the messages of the type that the tokens spell. Within are the names that led to it.
func named(types map[string][]string, tokens, within []string) ([]string, error) {
	var found []string
	parts := split(tokens, "|")
	if len(parts) > 1 {
		for _, part := range parts {
			names, err := named(types, part, within)
			if err != nil {
				return nil, err
			}
			found = append(found, names...)
		}
		return found, nil
	}
	if len(tokens) == 1 {
		name := tokens[0][strings.LastIndex(tokens[0], ".")+1:]
		body, ok := types[name]
		if !ok || slices.Contains(within, name) {
			return nil, fmt.Errorf("%s isn't a type of messages", name)
		}
		return named(types, body, append(within, name))
	}
	if closing(tokens) != len(tokens)-1 {
		return nil, fmt.Errorf("can't read %.100q", strings.Join(tokens, " "))
	}
	inner := tokens[1 : len(tokens)-1]
	if tokens[0] == "(" {
		return named(types, inner, within)
	}
	var kinds, subs []string
	for _, field := range split(inner, ";") {
		parts := split(field, ":")
		if len(parts) > 2 { // no semicolon between two fields, for example
			return nil, fmt.Errorf("can't read %.100q", strings.Join(field, " "))
		}
		var err error
		for _, word := range parts[0] {
			key := strings.Trim(word, `'"`)
			if key != "type" && key != "subtype" && key != "request" {
				continue
			}
			if len(parts) != 2 || len(parts[0]) != 1 || word != key { // optional, readonly or quoted
				return nil, fmt.Errorf("can't read %.100q", strings.Join(field, " "))
			}
			switch key {
			case "type":
				kinds, err = literals(parts[1])
			case "subtype":
				subs, err = literals(parts[1])
			case "request":
				subs, err = named(types, parts[1], within)
			}
		}
		if err != nil {
			return nil, err
		}
	}
	switch {
	case len(kinds) == 0 && len(subs) == 0:
		return nil, fmt.Errorf("no type in %.100q", strings.Join(tokens, " "))
	case len(kinds) == 0:
		return subs, nil
	case len(subs) == 0:
		return kinds, nil
	}
	for _, kind := range kinds {
		for _, sub := range subs {
			found = append(found, kind+"/"+sub)
		}
	}
	return found, nil
}

// literals is the strings of a union of nothing else.
func literals(tokens []string) ([]string, error) {
	var found []string
	for _, part := range split(tokens, "|") {
		if len(part) != 1 || part[0][0] != '\'' {
			return nil, fmt.Errorf("%.100q isn't one of some strings", strings.Join(tokens, " "))
		}
		found = append(found, strings.Trim(part[0], "'"))
	}
	return found, nil
}

// split cuts the tokens at each sep outside brackets.
func split(tokens []string, sep string) [][]string {
	var parts [][]string
	from := 0
	for i := 0; i < len(tokens); i++ {
		switch tokens[i] {
		case sep:
			parts = append(parts, tokens[from:i])
			from = i + 1
		case "(", "[", "{":
			i = closing(tokens[i:]) + i
		}
	}
	return append(parts, tokens[from:])
}

// closing is where the bracket that the tokens begin with closes, or their number if it doesn't.
func closing(tokens []string) int {
	depth := 0
	for i, t := range tokens {
		switch t {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		}
		if depth == 0 {
			return i
		}
	}
	return len(tokens)
}
