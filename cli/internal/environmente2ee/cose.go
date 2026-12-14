package environmente2ee

const (
	coseSign1Tag = uint64(18)
	coseAlgEdDSA = int64(-8)
)

type signedDocument struct {
	Raw         []byte
	Body        []byte
	Protected   []byte
	KeyID       string
	ContentType string
	Signature   []byte
}
