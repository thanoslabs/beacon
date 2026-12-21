package inhibit

// Steps is how many pairs of alerts the last call of Inhibited compared.
func (i *Inhibitor) Steps() int64 { return i.steps.Load() }

// MaxLinks is maxLinks.
const MaxLinks = maxLinks
