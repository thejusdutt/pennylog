package lab

import "regexp"

var warnRE = regexp.MustCompile(`"level":"(WARN|WARNING|ERROR|FATAL|CRITICAL)"|^[^{]*\b(WARN|WARNING|ERROR|FATAL|CRITICAL)\b`)

// PlainLine is the lab's own rule for real corpora, written apart from the
// library's classifier so that the gate can catch mistakes in it.
func PlainLine(l []byte) bool { return warnRE.Match(l) }
