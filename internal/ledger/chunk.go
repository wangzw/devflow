package ledger

// defaultSQLIDChunkSize keeps each IN list well below SQLite's 32766 bound-variable limit.
const defaultSQLIDChunkSize = 10000

// sqlIDChunkSize is a variable only so the package's tests can lower it before they run.
var sqlIDChunkSize = defaultSQLIDChunkSize

// forEachIDChunk calls fn with each chunk of ids in first-occurrence order,
// dropping duplicate IDs so each ID is queried at most once.
func forEachIDChunk[T ~int | ~int64](ids []T, fn func([]T) error) error {
	if len(ids) == 0 {
		return nil
	}
	unique := make([]T, 0, len(ids))
	seen := make(map[T]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	for start := 0; start < len(unique); start += sqlIDChunkSize {
		end := min(start+sqlIDChunkSize, len(unique))
		if err := fn(unique[start:end]); err != nil {
			return err
		}
	}
	return nil
}
