package environmente2ee

type AuthorityTransitionAbortClaims struct {
	AccountID         string
	ActiveAuthorityID DocumentID
	TransitionID      DocumentID
	OperationID       [16]byte
}

type AuthorityTransitionAbort struct {
	AuthorityTransitionAbortClaims
	RootKeyID string
	ID        DocumentID
	Raw       []byte
}
