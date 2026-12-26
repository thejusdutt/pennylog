# Method

Working rules for this project. Each one names the failure it targets. A rule
that does not help is removed; see [self.md](self.md).

1. **Ask who reads the output, and with what tool, before choosing a format.**
   Target: the packed design, thrown away after a full codec.
2. **For a new fast path, count how often it is taken before tuning anything.**
   Target: the hash lookup that found its own insertion; 91% of bytes took the
   slow path and the size table alone did not say why.
3. **Test every table size, index and bit width at its maximum value.**
   Target: a 128-entry index coded in 7 bits.
4. **Predict a number, with its unit, before a round; record the miss.**
5. **`./check.sh` passes before every commit.** Vet, race tests and the lab
   gate run side by side.
6. **A gate gets mutation tests before its pass is believed.** Each promise is
   broken on purpose and the gate must object.
   Target: a gate that passes because it does not look.
7. **Reread new concurrent or stateful code once, asking "what if this is
   called from inside itself, twice, or never", before the first run.**
   Target: bugs that a workload replay cannot reach.
8. **For each component list its lifecycle states (init, running, overlapping,
   frozen, killed) and write one test per state before calling it done.**
   Target: the four Lambda bugs of round 5, which passed the lab, the fuzzer,
   the race detector and a run against the real runtime.

Not yet proven: rules 2 and 3 come from the abandoned codec and have had no
occasion since. Removed: predicting how long a round takes (see [self.md](self.md)).
