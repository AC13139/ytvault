package nfoclean

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// nfo is a parsed episode NFO.
type nfo struct {
	tokens []xml.Token
	root   string
	// rootSpace is the namespace of the root element, so a number that is
	// inserted sits in the same namespace as the rest of the file.
	rootSpace string

	season  int
	episode int
	// hasNumbers reports whether the file carries a usable episode number.
	hasNumbers bool
	// hasSeason and hasEpisode report which of the two tags are there.
	hasSeason  bool
	hasEpisode bool
	// hasDeclaration reports whether the file starts with an XML
	// declaration of its own.
	hasDeclaration bool
	uniqueID       string
}

// readNFO parses an NFO. The file is not read whole: a media server can
// write one of any size.
func readNFO(path string) (*nfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxNFOSize))
	if err != nil {
		return nil, err
	}
	return parseNFO(data)
}

// parseNFO reads the tokens of an NFO and the episode numbers in it.
func parseNFO(data []byte) (*nfo, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	doc := &nfo{}
	depth := 0
	child := ""
	var seasonText, episodeText, idText string
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse nfo: %w", err)
		}
		switch t := tok.(type) {
		case xml.ProcInst:
			if t.Target == "xml" {
				doc.hasDeclaration = true
			}
		case xml.StartElement:
			depth++
			if depth == 1 {
				doc.root = t.Name.Local
				doc.rootSpace = t.Name.Space
			}
			if depth == 2 {
				child = t.Name.Local
			}
		case xml.EndElement:
			if depth == 2 {
				child = ""
			}
			depth--
		case xml.CharData:
			switch child {
			case "season":
				seasonText += string(t)
			case "episode":
				episodeText += string(t)
			case "uniqueid":
				idText += string(t)
			}
		}
		doc.tokens = append(doc.tokens, copyToken(tok))
	}
	doc.uniqueID = strings.TrimSpace(idText)
	season, err1 := strconv.Atoi(strings.TrimSpace(seasonText))
	episode, err2 := strconv.Atoi(strings.TrimSpace(episodeText))
	doc.hasSeason = err1 == nil
	doc.hasEpisode = err2 == nil
	if err1 == nil && err2 == nil && season >= 0 && episode >= 1 {
		doc.season, doc.episode, doc.hasNumbers = season, episode, true
	}
	return doc, nil
}

// copyToken detaches a token from the decoder's buffer. The decoder reuses
// the memory behind the character data, the comments and the processing
// instructions, so a token kept for later is overwritten by the next read.
func copyToken(tok xml.Token) xml.Token {
	switch t := tok.(type) {
	case xml.CharData:
		return t.Copy()
	case xml.Comment:
		return t.Copy()
	case xml.Directive:
		return t.Copy()
	case xml.ProcInst:
		return t.Copy()
	}
	return tok
}

// withMissingNumbers returns the NFO with a season and an episode number
// that it does not have yet. Everything else is kept: the plot, the actors
// and the numbers that are already there are the media server's, and a
// number that is present is never changed.
func (doc *nfo) withMissingNumbers(season, episode int) ([]byte, error) {
	if doc.hasSeason && doc.hasEpisode {
		return nil, errors.New("the file already has both numbers")
	}
	var out []xml.Token
	out = append(out, doc.tokens...)

	add := []xml.Token{}
	if !doc.hasSeason {
		add = append(add, element(doc.rootSpace, "season", strconv.Itoa(season))...)
	}
	if !doc.hasEpisode {
		add = append(add, element(doc.rootSpace, "episode", strconv.Itoa(episode))...)
	}
	idx := -1
	for i := len(out) - 1; i >= 0; i-- {
		if se, ok := out[i].(xml.EndElement); ok && se.Name.Local == doc.root {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, errors.New("no end tag to insert the numbers before")
	}
	merged := make([]xml.Token, 0, len(out)+len(add))
	merged = append(merged, out[:idx]...)
	merged = append(merged, add...)
	merged = append(merged, out[idx:]...)
	out = merged

	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	for _, tok := range out {
		if err := enc.EncodeToken(tok); err != nil {
			return nil, fmt.Errorf("encode nfo: %w", err)
		}
	}
	if err := enc.Flush(); err != nil {
		return nil, fmt.Errorf("encode nfo: %w", err)
	}
	body := buf.Bytes()
	if !doc.hasDeclaration {
		body = append([]byte(xml.Header), body...)
	}
	return append(body, '\n'), nil
}

// element builds the tokens of an element with a text.
func element(space, name, value string) []xml.Token {
	tag := xml.StartElement{Name: xml.Name{Space: space, Local: name}}
	end := xml.EndElement{Name: tag.Name}
	return []xml.Token{tag, xml.CharData(value), end}
}
