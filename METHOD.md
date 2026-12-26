# Method

Working rules for this project. Each one names the failure it targets. A rule
that does not help is removed; see `SELF.md`.

1. **Ask who reads the output, and with what tool, before choosing a format.**
   Target: the packed design, thrown away after a full codec.
2. **For a new fast path, count how often it is taken before tuning anything.**
   Target: the hash lookup that found its own insertion; 91% of bytes took the
   slow path and the size table alone did not say why.
3. **Test every table size, index and bit width at its maximum value.**
   Target: a 128-entry index coded in 7 bits.
4. **Predict a number and a duration before a round; record the miss.**
5. **`./check.sh` passes before every commit.** Vet, race tests and the lab
   gate run side by side.
