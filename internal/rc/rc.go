// Package rc is a carryless binary arithmetic coder with 64-bit bounds.
// One type does both directions, so the modelling code above it exists once.
package rc

// Coder codes bits against 16-bit probabilities. Integer arithmetic only:
// the result must be the same on every CPU.
type Coder struct {
	lo, hi uint64
	x      uint64
	buf    []byte
	pos    int
	base   int
	dec    bool
}

// Encode resets c to append to buf.
func (c *Coder) Encode(buf []byte) { *c = Coder{hi: ^uint64(0), buf: buf, base: len(buf)} }

// Decode resets c to read from buf. Bytes past the end read as zero.
func (c *Coder) Decode(buf []byte) {
	*c = Coder{hi: ^uint64(0), buf: buf, dec: true}
	for i := 0; i < 8; i++ {
		c.x = c.x<<8 | uint64(c.next())
	}
}

func (c *Coder) next() byte {
	c.pos++
	if c.pos <= len(c.buf) {
		return c.buf[c.pos-1]
	}
	return 0
}

// Overrun reports how many bytes past the end were consumed.
func (c *Coder) Overrun() int { return c.pos - len(c.buf) }

// Decoding reports the direction.
func (c *Coder) Decoding() bool { return c.dec }

// Bit codes bit with P(1) = p/65536, 0 < p < 65536. When decoding, the
// argument is ignored and the decoded bit is returned.
func (c *Coder) Bit(bit int, p uint32) int {
	mid := c.lo + (c.hi-c.lo)>>16*uint64(p)
	if c.dec {
		bit = 0
		if c.x <= mid {
			bit = 1
		}
	}
	if bit != 0 {
		c.hi = mid
	} else {
		c.lo = mid + 1
	}
	for (c.lo^c.hi)>>56 == 0 {
		if c.dec {
			c.x = c.x<<8 | uint64(c.next())
		} else {
			c.buf = append(c.buf, byte(c.hi>>56))
		}
		c.lo <<= 8
		c.hi = c.hi<<8 | 255
	}
	return bit
}

// Finish writes the fewest bytes that still decode when followed by zeros.
func (c *Coder) Finish() []byte {
	for n := 0; n <= 8; n++ {
		// Smallest value >= lo with only the top n bytes set.
		var v uint64
		if n > 0 {
			low := ^uint64(0) >> (8 * uint(n))
			if n == 8 {
				low = 0
			}
			v = (c.lo + low) &^ low
			if c.lo > ^uint64(0)-low {
				continue
			}
		}
		if v >= c.lo && v <= c.hi {
			for i := 0; i < n; i++ {
				c.buf = append(c.buf, byte(v>>(56-8*uint(i))))
			}
			break
		}
	}
	for len(c.buf) > c.base && c.buf[len(c.buf)-1] == 0 {
		c.buf = c.buf[:len(c.buf)-1]
	}
	return c.buf
}
