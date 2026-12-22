package vendors

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"go.jacobcolvin.com/dotfiles/tools/mcp-destiny/bungie"
	"go.jacobcolvin.com/dotfiles/tools/mcp-destiny/definitions"
)

func TestReadOwned(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		augments int
		want     bool
	}{
		"no flags": {
			want: false,
		},
		"owned": {
			augments: augmentOwned,
			want:     true,
		},
		"owned among other flags": {
			augments: augmentOwned | 8 | 256,
			want:     true,
		},
		"other flags": {
			augments: 8 | 256,
			want:     false,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			resp := &bungie.VendorsResponse{}
			resp.Sales.Data = map[uint32]bungie.VendorSales{
				1: {SaleItems: map[int]bungie.VendorSale{
					0: {ItemHash: 10, Quantity: 1, SaleStatus: 8, Augments: tc.augments},
				}},
			}

			defs := &definitions.Defs{VendorItems: map[uint32]string{10: "Death Adder"}}

			got := Read(resp, defs)

			if assert.Len(t, got, 1) && assert.Equal(t, 1, got[0].SaleCount()) {
				assert.Equal(t, tc.want, got[0].Groups[0].Sales[0].Owned)
			}
		})
	}
}

func TestAttunements(t *testing.T) {
	t.Parallel()

	const (
		world       uint32 = 3611756231
		soloOps     uint32 = 4035770216
		fireteamOps uint32 = 1137601706
		ironBanner  uint32 = 2472648659
		other       uint32 = 42
	)

	deactivate := Sale{Name: "Deactivate Attunement", Available: true}
	deathAdder := Sale{Name: "Death Adder", Reasons: []string{"Attunement already active"}, Owned: true}
	cryMutiny := Sale{Name: "Cry Mutiny", Available: true}
	multimach := Sale{Name: "Multimach CCX", Owned: true}
	positive := Sale{Name: "Positive Outlook", Owned: true}

	tests := map[string]struct {
		vendors []Vendor
		want    []Attunement
	}{
		"no vendors": {
			want: nil,
		},
		"screen order and attuned items": {
			vendors: []Vendor{
				{
					Hash: ironBanner, Name: "Iron Banner Attunement",
					Groups: []SaleGroup{{Sales: []Sale{deactivate}}, {Sales: []Sale{multimach}}},
				},
				{
					Hash: soloOps, Name: "Solo Ops Attunement",
					Groups: []SaleGroup{{Sales: []Sale{deactivate, cryMutiny}}},
				},
				{
					Hash: world, Name: "World Attunement",
					Groups: []SaleGroup{{Sales: []Sale{deactivate, cryMutiny, deathAdder}}},
				},
			},
			want: []Attunement{
				{Activity: "World", Attuned: []Sale{deathAdder}, Hash: world},
				{Activity: "Solo Ops", Hash: soloOps},
				{Activity: "Iron Banner", Attuned: []Sale{multimach}, Hash: ironBanner},
			},
		},
		"other vendors": {
			vendors: []Vendor{
				{Hash: other, Name: "Other Attunement", Groups: []SaleGroup{{Sales: []Sale{positive}}}},
				{Hash: fireteamOps, Name: "Fireteam Ops Attunement", Groups: []SaleGroup{{Sales: []Sale{positive}}}},
			},
			want: []Attunement{
				{Activity: "Fireteam Ops", Attuned: []Sale{positive}, Hash: fireteamOps},
			},
		},
		"vendor without a definition": {
			vendors: []Vendor{{Hash: soloOps, Name: "Vendor 4035770216"}},
			want:    []Attunement{{Activity: "Vendor 4035770216", Hash: soloOps}},
		},
		"disabled vendor": {
			vendors: []Vendor{{Hash: soloOps, Name: "Solo Ops Attunement", Disabled: true}},
			want:    []Attunement{{Activity: "Solo Ops", Hash: soloOps, Disabled: true}},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, Attunements(tc.vendors))
		})
	}
}
