package dbevidence

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SourceError is a redacted, machine-classified error from database catalog
// collection or inspection. It never carries hosts, users, or credentials.
type SourceError struct {
	Code     string
	SourceID string
	Op       string
	// Object names the catalog object the operation stopped on when one is
	// known (a table that uses an unsupported feature); never a host, user,
	// or credential.
	Object      string
	objectKnown bool // An unqualified catalog identifier can be empty.
	objectName  CatalogObjectName
}

func (err *SourceError) Error() string {
	return fmt.Sprintf("database source %s: %s (%s)", err.SourceID, err.Code, err.Op)
}

// SetObjectName binds a structured catalog object identity to the error and
// populates Object with its raw label.
func (err *SourceError) SetObjectName(name CatalogObjectName) {
	err.objectKnown = true
	err.objectName = name
	err.Object = name.Label(func(value string) string { return value })
}

// SetRawObject binds an unqualified catalog object name to the error.
func (err *SourceError) SetRawObject(object string) {
	err.objectKnown = true
	err.objectName = CatalogObjectName{}
	err.Object = object
}

// CatalogObjectName keeps catalog identifiers apart until display. Delimiters
// can also occur in the identifiers themselves, so a joined name cannot be
// split safely later.
type CatalogObjectName struct {
	Namespace string
	Table     string
	Member    string
}

// Label formats the catalog object name using component for each identifier.
func (name CatalogObjectName) Label(component func(string) string) string {
	label := component(name.Namespace) + "." + component(name.Table)
	if name.Member != "" {
		label += " (" + component(name.Member) + ")"
	}
	return label
}

// DisplayObject returns the object name for a single-line diagnostic.
func (err *SourceError) DisplayObject() string {
	if err.objectName.Namespace != "" {
		return err.objectName.Label(quoteCatalogIdentifier)
	}
	if err.Object == "" && !err.objectKnown {
		return ""
	}
	return quoteCatalogIdentifier(err.Object)
}

// Quote escapes control characters as well as the quote and backslash
// characters that would otherwise be confused with the display syntax.
func quoteCatalogIdentifier(name string) string {
	if name == "" || !utf8.ValidString(name) || strings.IndexFunc(name, func(r rune) bool {
		return strings.ContainsRune(`.()"\`, r) || unicode.IsSpace(r) || !unicode.IsPrint(r)
	}) >= 0 {
		return strconv.Quote(name)
	}
	return name
}
