// Package data supplies the first level of the environment spiral.
package data

import (
	"fmt"
	"math"

	"github.com/trimble-oss/tierceron-nute-core/mashupsdk"
)

// Environments returns just the two first-level nodes, without loading tenants
// or dataflow statistics from Vault.
func Environments() []*mashupsdk.MashupDetailedElement {
	names := [...]string{"dev", "QA"}
	elements := make([]*mashupsdk.MashupDetailedElement, 0, len(names))
	for index, name := range names {
		id := int64(index + 1)
		elements = append(elements, &mashupsdk.MashupDetailedElement{
			Id:          id,
			State:       &mashupsdk.MashupElementState{Id: id, State: int64(mashupsdk.Init)},
			Name:        name,
			Alias:       "It",
			Description: name + " environment",
			Data:        fmt.Sprintf(`{"environment":%q}`, name),
			Renderer:    "Element",
			Genre:       "Environment",
			Parentids:   []int64{},
			Childids:    []int64{},
		})
	}
	return elements
}

// BinetFormula is shared by the environment view and the topology renderer.
func BinetFormula(n float64) complex128 {
	sqrtFive := math.Sqrt(5)
	goldenRatio := (1 + sqrtFive) / 2
	realPart := (math.Pow(goldenRatio, n) - math.Cos(math.Pi*n)*math.Pow(goldenRatio, -n)) / sqrtFive
	imaginaryPart := -math.Sin(math.Pi*n) * math.Pow(goldenRatio, -n) / sqrtFive
	return complex(realPart, imaginaryPart)
}
