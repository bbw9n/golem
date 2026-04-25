package file

// ID is a canonical document URI.
type ID string

// Snapshot is an immutable copy of a file input at a DB revision.
type Snapshot struct {
	ID      ID
	Version int32
	Content []byte
	Hash    string
}
