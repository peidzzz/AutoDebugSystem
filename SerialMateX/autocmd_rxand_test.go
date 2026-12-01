package main

import (
	"reflect"
	"testing"
)

func TestSplitRxExpectations(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"   ", nil},
		{"OK", []string{"OK"}},
		{"  OK  ", []string{"OK"}},
		{"OK{AND}READY", []string{"OK", "READY"}},
		{"ok { and } ready", []string{"ok", "ready"}},
		{"OK{And}READY", []string{"OK", "READY"}},
		{"{AND}OK{AND}", []string{"OK"}},
		{"A{AND}{AND}B", []string{"A", "B"}},
		{"{AND}", nil},
		{"{AND} {AND}", nil},
		{"Width x2{AND}Speed 8GT/s{AND}ASPM L1", []string{"Width x2", "Speed 8GT/s", "ASPM L1"}},
		// 不是分隔符的花括号要原样保留
		{"A{ENTER}B", []string{"A{ENTER}B"}},
		{"A{ANDB}", []string{"A{ANDB}"}},
	}
	for _, c := range cases {
		got := splitRxExpectations(c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitRxExpectations(%q) = %#v, 期望 %#v", c.in, got, c.want)
		}
	}
}

func TestHasAndSeparator(t *testing.T) {
	yes := []string{"A{AND}B", "a{ and }b", "{AND}"}
	no := []string{"", "AND", "A{ANDB}", "A{ENTER}B", "A{AND"}
	for _, in := range yes {
		if !hasAndSeparator(in) {
			t.Errorf("hasAndSeparator(%q) = false, 期望 true", in)
		}
	}
	for _, in := range no {
		if hasAndSeparator(in) {
			t.Errorf("hasAndSeparator(%q) = true, 期望 false", in)
		}
	}
}