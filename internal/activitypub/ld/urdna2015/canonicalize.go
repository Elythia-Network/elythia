// Copyright 2015-2017 Piprate Limited
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// Modified by Elythia-Network: derived from ld/api_normalize.go,
// ld/id_issuer.go and ld/serialize_nquads.go of
// github.com/piprate/json-gold v0.8.0. Only URDNA2015 is kept, and the work
// of the canonicalization is bounded by a budget (see Canonicalize). The
// license is in the LICENSE file of this directory.

// Package urdna2015 implements the URDNA2015 canonicalization of an RDF
// dataset with a bound on its work.
package urdna2015

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/piprate/json-gold/ld"
)

// ErrBudgetExceeded is returned when the canonicalization would take more
// work than its budget.
var ErrBudgetExceeded = errors.New("urdna2015: canonicalization exceeds its work budget")

// Canonicalize returns the canonical n-quads of dataset (URDNA2015), the
// same string json-gold's Normalize returns with the n-quads format.
//
// budget bounds the work: one unit for each run of the Hash N-Degree Quads
// algorithm and one for each permutation it examines. When the budget runs
// out, the canonicalization stops and ErrBudgetExceeded is returned.
//
// json-gold には作業量を打ち切る仕組みが無い。URDNA2015 は区別の付かない
// blank node の置換を列挙するので、入力によって作業量が階乗で増える
// (本家が使う rdf-canonize は打ち切りの仕組みを持ち、本家は時間で打ち切る)。
// dataset は書き換える (quad の graph と blank node の識別子)。
func Canonicalize(dataset *ld.RDFDataset, budget int) (string, error) {
	na := &normalizer{
		blankNodeInfo:   make(map[string]*blankNodeInfo),
		canonicalIssuer: newIssuer("_:c14n"),
		budget:          budget,
	}
	if err := na.normalize(dataset); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, line := range na.lines {
		b.WriteString(line)
	}
	return b.String(), nil
}

type blankNodeInfo struct {
	quads   []*ld.Quad
	hash    string
	hasHash bool
}

type normalizer struct {
	blankNodeInfo    map[string]*blankNodeInfo
	hashToBlankNodes map[string][]string
	canonicalIssuer  *issuer
	quads            []*ld.Quad
	lines            []string
	budget           int
}

// spend uses one unit of the budget.
func (na *normalizer) spend() error {
	if na.budget <= 0 {
		return ErrBudgetExceeded
	}
	na.budget--
	return nil
}

func (na *normalizer) normalize(dataset *ld.RDFDataset) error {
	// 1) Create the normalisation state

	// 2) For every quad in input dataset:
	// json-gold と同じく graph の名前の順に関係なく集める (最後に行を並べ替える)。
	for graphName, triples := range dataset.Graphs {
		if graphName == "@default" {
			graphName = ""
		}
		for _, quad := range triples {
			if graphName != "" {
				if strings.HasPrefix(graphName, "_:") {
					quad.Graph = ld.NewBlankNode(graphName)
				} else {
					quad.Graph = ld.NewIRI(graphName)
				}
			}
			na.quads = append(na.quads, quad)

			// 2.1) For each blank node that occurs in the quad, add a
			// reference to the quad using the blank node identifier in the
			// blank node to quads map, creating a new entry if necessary.
			for _, attrNode := range []ld.Node{quad.Subject, quad.Object, quad.Graph} {
				if attrNode == nil || !ld.IsBlankNode(attrNode) {
					continue
				}
				id := attrNode.GetValue()
				info, ok := na.blankNodeInfo[id]
				if !ok {
					info = &blankNodeInfo{}
					na.blankNodeInfo[id] = info
				}
				info.quads = append(info.quads, quad)
			}
		}
	}

	// 3) Create a list of non-normalized blank node identifiers and populate
	// it using the keys from the blank node to quads map.
	nonNormalized := make(map[string]bool, len(na.blankNodeInfo))
	for id := range na.blankNodeInfo {
		nonNormalized[id] = true
	}

	// 4) Initialize simple, a boolean flag, to true.
	simple := true

	// 5) While simple is true, issue canonical identifiers for blank nodes:
	for simple {
		// 5.1) Set simple to false.
		simple = false

		// 5.2) Clear hash to blank nodes map.
		na.hashToBlankNodes = make(map[string][]string)

		// 5.3) For each blank node identifier in non-normalized identifiers:
		for id := range nonNormalized {
			// 5.3.1) Create a hash according to the Hash First Degree Quads
			// algorithm. 5.3.2) Add hash and identifier to hash to blank
			// nodes map.
			h := na.hashFirstDegreeQuads(id)
			na.hashToBlankNodes[h] = append(na.hashToBlankNodes[h], id)
		}

		// 5.4) For each hash to identifier list mapping in hash to blank
		// nodes map, lexicographically-sorted by hash:
		for _, h := range sortedKeys(na.hashToBlankNodes) {
			idList := na.hashToBlankNodes[h]
			// 5.4.1) If the length of identifier list is greater than 1,
			// continue to the next mapping.
			if len(idList) > 1 {
				continue
			}
			// 5.4.2) Issue a canonical identifier. 5.4.3) Remove it from
			// non-normalized identifiers. 5.4.4) Remove hash from the map.
			// 5.4.5) Set simple to true.
			id := idList[0]
			na.canonicalIssuer.getID(id)
			delete(nonNormalized, id)
			delete(na.hashToBlankNodes, h)
			simple = true
		}
	}

	// 6) For each hash to identifier list mapping in hash to blank nodes map,
	// lexicographically-sorted by hash:
	for _, h := range sortedKeys(na.hashToBlankNodes) {
		idList := na.hashToBlankNodes[h]
		// 6.1) Create hash path list.
		hashPaths := make(map[string][]*issuer)

		// 6.2) For each blank node identifier in identifier list:
		for _, id := range idList {
			// 6.2.1) Skip it when a canonical identifier has already been
			// issued.
			if na.canonicalIssuer.hasID(id) {
				continue
			}
			// 6.2.2) Create temporary issuer. 6.2.3) Issue a temporary
			// identifier for identifier.
			tmp := newIssuer("_:b")
			tmp.getID(id)

			// 6.2.4) Run the Hash N-Degree Quads algorithm and append the
			// result to the hash path list.
			resultHash, resultIssuer, err := na.hashNDegreeQuads(id, tmp)
			if err != nil {
				return err
			}
			hashPaths[resultHash] = append(hashPaths[resultHash], resultIssuer)
		}

		// 6.3) For each result in the hash path list, lexicographically-sorted
		// by the hash in result: issue canonical identifiers in the order
		// the temporary issuer issued them.
		for _, ph := range sortedKeys(hashPaths) {
			for _, resultIssuer := range hashPaths[ph] {
				for _, existing := range resultIssuer.existingOrder {
					na.canonicalIssuer.getID(existing)
				}
			}
		}
	}

	// 7) For each quad, replace the blank node identifiers by the canonical
	// ones and add the quad to the normalized dataset.
	na.lines = make([]string, len(na.quads))
	for i, quad := range na.quads {
		for _, nodePtr := range []*ld.Node{&quad.Subject, &quad.Object, &quad.Graph} {
			if *nodePtr == nil {
				continue
			}
			v := (*nodePtr).GetValue()
			if ld.IsBlankNode(*nodePtr) && !strings.HasPrefix(v, "_:c14n") {
				*nodePtr = ld.NewBlankNode(na.canonicalIssuer.getID(v))
			}
		}
		var name string
		if quad.Graph != nil {
			name = quad.Graph.GetValue()
		}
		na.lines[i] = toNQuad(quad, name)
	}

	// sort normalized output
	sort.Strings(na.lines)
	return nil
}

// 4.6) Hash First Degree Quads
func (na *normalizer) hashFirstDegreeQuads(id string) string {
	info := na.blankNodeInfo[id]
	if info.hasHash {
		return info.hash
	}

	// 1) Initialize nquads. 2) Get the quads of the blank node. 3) Serialize
	// each quad with the blank nodes replaced by _:a (the reference blank
	// node) or _:z (any other).
	nquads := make([]string, 0, len(info.quads))
	for _, quad := range info.quads {
		graphCopy := modifyFirstDegreeComponent(id, quad.Graph)
		var name string
		if graphCopy != nil {
			name = graphCopy.GetValue()
		}
		quadCopy := ld.NewQuad(
			modifyFirstDegreeComponent(id, quad.Subject),
			quad.Predicate,
			modifyFirstDegreeComponent(id, quad.Object),
			name,
		)
		nquads = append(nquads, toNQuad(quadCopy, name))
	}

	// 4) Sort nquads. 5) Return the hash of the sorted, joined nquads.
	sort.Strings(nquads)
	h := sha256.New()
	for _, nq := range nquads {
		h.Write([]byte(nq))
	}
	info.hash = encodeHex(h.Sum(nil))
	info.hasHash = true
	return info.hash
}

func modifyFirstDegreeComponent(id string, component ld.Node) ld.Node {
	if !ld.IsBlankNode(component) {
		return component
	}
	if component.GetValue() == id {
		return ld.NewBlankNode("_:a")
	}
	return ld.NewBlankNode("_:z")
}

// 4.7) Hash Related Blank Node
func (na *normalizer) hashRelatedBlankNode(related string, quad *ld.Quad, iss *issuer, position string) string {
	// 1) Prefer the canonical identifier, then the one issued by issuer, and
	// last the result of the Hash First Degree Quads algorithm.
	var id string
	switch {
	case na.canonicalIssuer.hasID(related):
		id = na.canonicalIssuer.getID(related)
	case iss.hasID(related):
		id = iss.getID(related)
	default:
		id = na.hashFirstDegreeQuads(related)
	}

	// 2) position. 3) If position is not g, the predicate. 4) identifier.
	md := sha256.New()
	md.Write([]byte(position))
	if position != "g" {
		md.Write([]byte("<" + quad.Predicate.GetValue() + ">"))
	}
	md.Write([]byte(id))
	// 5) Return the hash.
	return encodeHex(md.Sum(nil))
}

// 4.8) Hash N-Degree Quads
func (na *normalizer) hashNDegreeQuads(id string, iss *issuer) (string, *issuer, error) {
	if err := na.spend(); err != nil {
		return "", nil, err
	}

	// 1)-3) Create the hash to related blank nodes map.
	hashToRelated := na.createHashToRelated(id, iss)

	// 4) Create data to hash.
	md := sha256.New()

	// 5) For each related hash to blank node list mapping, sorted
	// lexicographically by related hash:
	for _, h := range sortedKeys(hashToRelated) {
		blankNodes := hashToRelated[h]
		// 5.1) Append the related hash to the data to hash.
		md.Write([]byte(h))

		// 5.2) Create a string chosen path. 5.3) Create an unset chosen
		// issuer variable.
		chosenPath := ""
		var chosenIssuer *issuer

		// 5.4) For each permutation of blank node list:
		perm := newPermutator(blankNodes)
		for perm.hasNext() {
			permutation := perm.next()
			if err := na.spend(); err != nil {
				return "", nil, err
			}

			// 5.4.1) Create a copy of issuer. 5.4.2) Create a string path.
			// 5.4.3) Create a recursion list.
			issuerCopy := iss.clone()
			path := ""
			var recursionList []string

			// 5.4.4) For each related in permutation:
			skip := false
			for _, related := range permutation {
				if na.canonicalIssuer.hasID(related) {
					// 5.4.4.1) Append the canonical identifier.
					path += na.canonicalIssuer.getID(related)
				} else {
					// 5.4.4.2.1) If issuer copy has not issued an identifier
					// for related, append related to recursion list.
					if !issuerCopy.hasID(related) {
						recursionList = append(recursionList, related)
					}
					// 5.4.4.2.2) Append the identifier issued by issuer copy.
					path += issuerCopy.getID(related)
				}
				// 5.4.4.3) Skip to the next permutation when path is already
				// greater than chosen path.
				if chosenPath != "" && len(path) >= len(chosenPath) && path > chosenPath {
					skip = true
					break
				}
			}
			if skip {
				continue
			}

			// 5.4.5) For each related in recursion list:
			for _, related := range recursionList {
				// 5.4.5.1) Recurse with issuer copy.
				resultHash, resultIssuer, err := na.hashNDegreeQuads(related, issuerCopy)
				if err != nil {
					return "", nil, err
				}
				// 5.4.5.2)-5.4.5.4) Append the identifier and the hash, and
				// replace issuer copy.
				path += issuerCopy.getID(related)
				path += "<" + resultHash + ">"
				issuerCopy = resultIssuer

				// 5.4.5.5) Skip to the next permutation when path is already
				// greater than chosen path.
				if chosenPath != "" && len(path) >= len(chosenPath) && path > chosenPath {
					skip = true
					break
				}
			}
			if skip {
				continue
			}

			// 5.4.6) Keep the lexicographically least path.
			if chosenPath == "" || path < chosenPath {
				chosenPath = path
				chosenIssuer = issuerCopy
			}
		}

		// 5.5) Append chosen path to data to hash. 5.6) Replace issuer with
		// chosen issuer.
		md.Write([]byte(chosenPath))
		iss = chosenIssuer
	}

	// 6) Return issuer and the hash of data to hash.
	return encodeHex(md.Sum(nil)), iss, nil
}

// createHashToRelated maps the hash of each blank node related to id (in the
// subject, object or graph name of its quads) to the related identifiers.
func (na *normalizer) createHashToRelated(id string, iss *issuer) map[string][]string {
	hashToRelated := make(map[string][]string)
	positions := [3]string{"s", "o", "g"}
	for _, quad := range na.blankNodeInfo[id].quads {
		for i, attrNode := range []ld.Node{quad.Subject, quad.Object, quad.Graph} {
			if attrNode == nil || !ld.IsBlankNode(attrNode) {
				continue
			}
			related := attrNode.GetValue()
			if related == id {
				continue
			}
			h := na.hashRelatedBlankNode(related, quad, iss, positions[i])
			hashToRelated[h] = append(hashToRelated[h], related)
		}
	}
	return hashToRelated
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

const hexDigit = "0123456789abcdef"

func encodeHex(data []byte) string {
	buf := make([]byte, 0, len(data)*2)
	for _, b := range data {
		buf = append(buf, hexDigit[b>>4], hexDigit[b&0xf])
	}
	return string(buf)
}

// issuer issues identifiers, keeping track of the issued ones and their
// order (Issue Identifier algorithm).
type issuer struct {
	prefix        string
	counter       int
	existing      map[string]string
	existingOrder []string
}

func newIssuer(prefix string) *issuer {
	return &issuer{prefix: prefix, existing: make(map[string]string)}
}

func (ii *issuer) clone() *issuer {
	cpy := &issuer{
		prefix:        ii.prefix,
		counter:       ii.counter,
		existing:      make(map[string]string, len(ii.existing)),
		existingOrder: append([]string(nil), ii.existingOrder...),
	}
	for k, v := range ii.existing {
		cpy.existing[k] = v
	}
	return cpy
}

func (ii *issuer) getID(old string) string {
	if ex, ok := ii.existing[old]; ok {
		return ex
	}
	id := ii.prefix + fmt.Sprint(ii.counter)
	ii.counter++
	ii.existing[old] = id
	ii.existingOrder = append(ii.existingOrder, old)
	return id
}

func (ii *issuer) hasID(old string) bool {
	_, ok := ii.existing[old]
	return ok
}

// permutator enumerates the permutations of a list in the
// Steinhaus-Johnson-Trotter order, starting from the sorted list.
type permutator struct {
	list []string
	done bool
	left map[string]bool
}

func newPermutator(list []string) *permutator {
	p := &permutator{list: append([]string(nil), list...), left: make(map[string]bool, len(list))}
	sort.Strings(p.list)
	for _, e := range p.list {
		p.left[e] = true
	}
	return p
}

func (p *permutator) hasNext() bool { return !p.done }

func (p *permutator) next() []string {
	rval := append([]string(nil), p.list...)

	// get the largest mobile element k (mobile: greater than the one it is
	// looking at)
	k := ""
	pos := 0
	n := len(p.list)
	for i, element := range p.list {
		left := p.left[element]
		if (k == "" || element > k) &&
			((left && i > 0 && element > p.list[i-1]) || (!left && i < n-1 && element > p.list[i+1])) {
			k = element
			pos = i
		}
	}

	if k == "" {
		// no more permutations
		p.done = true
		return rval
	}
	// swap k and the element it is looking at
	swap := pos + 1
	if p.left[k] {
		swap = pos - 1
	}
	p.list[pos] = p.list[swap]
	p.list[swap] = k

	// reverse the direction of all elements larger than k
	for _, e := range p.list {
		if e > k {
			p.left[e] = !p.left[e]
		}
	}
	return rval
}

func toNQuad(triple *ld.Quad, graphName string) string {
	s := triple.Subject
	p := triple.Predicate
	o := triple.Object

	var b strings.Builder
	// subject is an IRI or bnode
	if ld.IsIRI(s) {
		b.WriteString("<" + escape(s.GetValue()) + ">")
	} else {
		b.WriteString(s.GetValue())
	}

	if ld.IsIRI(p) {
		b.WriteString(" <" + escape(p.GetValue()) + "> ")
	} else {
		b.WriteString(" " + escape(p.GetValue()) + " ")
	}

	// object is IRI, bnode or literal
	switch {
	case ld.IsIRI(o):
		b.WriteString("<" + escape(o.GetValue()) + ">")
	case ld.IsBlankNode(o):
		b.WriteString(o.GetValue())
	default:
		literal := o.(ld.Literal)
		b.WriteString("\"" + escape(literal.GetValue()) + "\"")
		if literal.Datatype == ld.RDFLangString {
			b.WriteString("@" + literal.Language)
		} else if literal.Datatype != ld.XSDString {
			b.WriteString("^^<" + escape(literal.Datatype) + ">")
		}
	}

	// graph
	if graphName != "" {
		if !strings.HasPrefix(graphName, "_:") {
			b.WriteString(" <" + escape(graphName) + ">")
		} else {
			b.WriteString(" " + graphName)
		}
	}

	b.WriteString(" .\n")
	return b.String()
}

func escape(str string) string {
	str = strings.ReplaceAll(str, "\\", "\\\\")
	str = strings.ReplaceAll(str, "\"", "\\\"")
	str = strings.ReplaceAll(str, "\n", "\\n")
	str = strings.ReplaceAll(str, "\r", "\\r")
	str = strings.ReplaceAll(str, "\t", "\\t")
	return str
}
