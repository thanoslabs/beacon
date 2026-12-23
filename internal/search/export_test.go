package search

// MostHeld is the most connections that searches of h held at once.
func (h *Handler) MostHeld() int { return int(h.most.Load()) }
