package lab

import "github.com/thejusdutt/pennylog"

// Modes are the configurations the lab reports.
func Modes() []*Mode {
	return []*Mode{
		{Name: "raw"},
		{Name: "group", Opts: &pennylog.Options{}},
		{Name: "group, ms times", Opts: &pennylog.Options{TimeDigits: 3}},
		{Name: "group, collapse", Opts: &pennylog.Options{Collapse: true}},
		{Name: "group, values to 1 KB", Opts: &pennylog.Options{MaxValue: 1024}},
		{Name: "quiet, 1 in 100 kept", Opts: &pennylog.Options{Quiet: true}},
		{Name: "quiet, all levers", Opts: &pennylog.Options{Quiet: true, TimeDigits: 3, Collapse: true, MaxValue: 1024}},
	}
}
