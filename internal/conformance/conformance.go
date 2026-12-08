// Package conformance holds what the <pkg>test conformance suites share.
package conformance

// KeyVariants returns keys that are pairwise different strings that a
// database collation may still compare as equal: they differ only in letter
// case, a trailing space, an accent, or Unicode normalization. A Store that
// compares keys byte for byte keeps every one apart. Each is at most six
// characters long, so it fits every key column.
func KeyVariants() []string {
	return []string{
		"Key-é",  // é precomposed
		"key-é",  // letter case, which case-insensitive collations fold
		"KEY-É",  // letter case of the accented letter too
		"Key-é ", // trailing space, which PAD SPACE collations ignore
		"Key-é", // é decomposed, which normalizing comparisons equate
		"Key-e",  // no accent, which accent-insensitive collations equate
	}
}
