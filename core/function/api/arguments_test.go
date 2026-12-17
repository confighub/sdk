// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package api

import (
	"reflect"
	"testing"
)

// A repeated argument is named as a stored Trigger or Invocation names it, skipping a suffix
// another argument already has; an argument already suffixed, or the only one of its parameter,
// keeps its name.
func TestSuffixRepeatedArguments(t *testing.T) {
	arguments := []FunctionArgument{
		{ParameterName: "expression", Value: "true"},
		{ParameterName: "param", Value: "a=1"},
		{ParameterName: "param", Value: "b=2"},
		{ParameterName: "param#2", Value: "c=3"},
		{ParameterName: "param", Value: "d=4"},
		{Value: "positional"},
		{Value: "positional"},
	}
	got := SuffixRepeatedArguments(arguments)
	var names []string
	for _, a := range got {
		names = append(names, a.ParameterName)
	}
	if want := []string{"expression", "param", "param#3", "param#2", "param#4", "", ""}; !reflect.DeepEqual(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}
	if arguments[2].ParameterName != "param" {
		t.Errorf("the arguments given were changed: %+v", arguments)
	}
}
