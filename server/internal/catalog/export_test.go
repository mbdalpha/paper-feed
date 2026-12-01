package catalog

// Halted is what a Public from HaltAt panics with.
type Halted string

// HaltAt returns p set to stop at step, by panicking with Halted, so nothing after it runs, as
// after a crash.
func HaltAt(p Public, step string) Public {
	p.halt = func(s string) {
		if s == step {
			panic(Halted(s))
		}
	}
	return p
}
