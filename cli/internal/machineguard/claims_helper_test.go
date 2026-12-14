package machineguard

// newClaimBook is an empty book for the claim tests (production builds its book from the reserved claims).
func newClaimBook() *claimBook { return &claimBook{Claims: map[string]claim{}} }
