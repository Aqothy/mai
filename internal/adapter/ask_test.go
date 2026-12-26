package adapter

import (
	"reflect"
	"testing"
)

// A person's answer is taken if the request offers it, and is a Stop only if they said nothing but no.
func TestTakes(t *testing.T) {
	ask := Ask{
		Questions: []Question{
			{Text: "one of two?", Options: []Option{{Label: "a"}, {Label: "b"}}, Own: true},
			{Text: "which of three?", Options: []Option{{Label: "c"}, {Label: "d"}, {Label: "e"}}, Many: true},
		},
		Choices: []Choice{{ID: "send", Answers: true}, {ID: "skip"}, {ID: "no", Comment: true, Stops: true}, {ID: "keep", Comment: true}},
	}
	given := func(x ...Given) Answer { return Answer{Choice: "send", Answers: x} }
	for _, x := range []struct {
		name   string
		answer Answer
		want   Answer
		stops  bool
	}{
		{"a button", Answer{Choice: "skip"}, Answer{Choice: "skip"}, false},
		{"a no", Answer{Choice: "no"}, Answer{Choice: "no"}, true},
		{"a no with nothing but spaces", Answer{Choice: "no", Text: " \n"}, Answer{Choice: "no"}, true},
		{"a no with a comment, taken as it is", Answer{Choice: "no", Text: "  use b\n"}, Answer{Choice: "no", Text: "  use b\n"}, false},
		{"another comment", Answer{Choice: "keep"}, Answer{Choice: "keep"}, false},
		{"answers", given(Given{Picks: []int{1}, Text: "\tor f "}, Given{Picks: []int{0, 2}}), given(Given{Picks: []int{1}, Text: "\tor f "}, Given{Picks: []int{0, 2}}), false},
		{"a question left out", given(Given{Text: "g"}, Given{}), given(Given{Text: "g"}, Given{}), false},
		{"a question with nothing but spaces", given(Given{Text: "\n "}, Given{}), given(Given{}, Given{}), false},
	} {
		got, stops, err := ask.Takes(x.answer)
		if err != nil || stops != x.stops || got.Choice != x.want.Choice || got.Text != x.want.Text || len(got.Answers) != len(x.want.Answers) ||
			len(got.Answers) > 0 && !reflect.DeepEqual(got.Answers, x.want.Answers) {
			t.Errorf("%s: %+v, stops: %v, %v", x.name, got, stops, err)
		}
	}
	for name, x := range map[string]Answer{
		"nothing":                      {},
		"a button it doesn't have":     {Choice: "Yes"},
		"a comment nobody would read":  {Choice: "skip", Text: "h"},
		"an answer too few":            given(Given{Text: "i"}),
		"an answer too many":           given(Given{}, Given{}, Given{}),
		"answers with another button":  {Choice: "skip", Answers: []Given{{}, {}}},
		"two options where one can be": given(Given{Picks: []int{0, 1}}, Given{}),
		"an option it doesn't have":    given(Given{Picks: []int{2}}, Given{}),
		"one before the first":         given(Given{Picks: []int{-1}}, Given{}),
		"an option twice":              given(Given{}, Given{Picks: []int{1, 1}}),
		"a text where none can be":     given(Given{}, Given{Text: "j"}),
	} {
		if got, _, err := ask.Takes(x); err == nil {
			t.Errorf("%s is taken as %+v", name, got)
		}
	}
	mine := given(Given{Text: "  "}, Given{})
	if _, _, err := ask.Takes(mine); err != nil || mine.Answers[0].Text != "  " {
		t.Error("the caller's answer is changed")
	}
}
