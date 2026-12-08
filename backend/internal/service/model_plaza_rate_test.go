//go:build unit

package service

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsValidModelPlazaCNYRate(t *testing.T) {
	tests := []struct {
		name string
		in   float64
		want bool
	}{
		{"default", 6.7, true},
		{"small positive", 0.01, true},
		{"upper bound", 1000, true},
		{"zero", 0, false},
		{"negative", -1, false},
		{"above upper bound", 1000.01, false},
		{"NaN", math.NaN(), false},
		{"+Inf", math.Inf(1), false},
		{"-Inf", math.Inf(-1), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, IsValidModelPlazaCNYRate(tt.in))
		})
	}
}

func TestParseModelPlazaCNYRate(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want float64
	}{
		{"empty falls back to default", "", DefaultModelPlazaCNYRate},
		{"whitespace falls back to default", "   ", DefaultModelPlazaCNYRate},
		{"garbage falls back to default", "abc", DefaultModelPlazaCNYRate},
		{"zero falls back to default", "0", DefaultModelPlazaCNYRate},
		{"negative falls back to default", "-3", DefaultModelPlazaCNYRate},
		{"too large falls back to default", "1000.5", DefaultModelPlazaCNYRate},
		{"NaN falls back to default", "NaN", DefaultModelPlazaCNYRate},
		{"Inf falls back to default", "Inf", DefaultModelPlazaCNYRate},
		{"valid value", "7.2", 7.2},
		{"valid value with spaces", " 7.25 ", 7.25},
		{"upper bound", "1000", 1000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, parseModelPlazaCNYRate(tt.in))
		})
	}
}
