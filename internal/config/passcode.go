package config

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
)

// Matter setup passcodes are 27-bit numbers rendered as 8 decimal digits. The
// specification (Core 1.4 §5.1.1.6 and §5.1.7.1) only restricts the range and
// forbids a short list of trivially guessable values; the Verhoeff check digit
// belongs to the pairing code string that transports the passcode, not to the
// passcode itself.
const (
	PasscodeMin = 1
	PasscodeMax = 99999998
)

// InvalidPasscodes must never be used for PASE (Core §5.1.7.1).
var InvalidPasscodes = map[int]bool{
	0: true, 11111111: true, 22222222: true, 33333333: true,
	44444444: true, 55555555: true, 66666666: true, 77777777: true,
	88888888: true, 99999999: true, 12345678: true, 87654321: true,
}

// ValidPasscode reports whether a passcode may be used for commissioning.
func ValidPasscode(passcode int) bool {
	return passcode >= PasscodeMin && passcode <= PasscodeMax && !InvalidPasscodes[passcode]
}

// GeneratePasscode returns a uniformly random valid passcode.
func GeneratePasscode() int {
	var b [4]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			// The platform random source is broken; the daemon cannot run
			// safely without it.
			panic("config: cannot read random bytes: " + err.Error())
		}
		// 27 random bits, then discard out-of-range draws. Rejection keeps the
		// distribution uniform, which §5.1.7 requires.
		p := int(binary.BigEndian.Uint32(b[:]) & 0x07ffffff)
		if ValidPasscode(p) {
			return p
		}
	}
}

// PasscodeString formats a passcode with leading zeros preserved.
func PasscodeString(passcode int) string {
	return fmt.Sprintf("%08d", passcode)
}
