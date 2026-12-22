package vendors

import "strings"

// attunementVendors lists the vendors that the Attunement screen of the
// game opens, in the order of the screen. Each sale of the screen vendor
// 4288512789 is a dummy item, and the preview vendor of its item
// definition names one of these vendors. The service of Agg's Destiny Vault
// Manager withholds the definitions of dummy items. The list therefore
// records the preview vendors of Bungie manifest version
// 245114.26.10.13.2000-1-bnet.66137.
var attunementVendors = []uint32{
	3339357685, // Distortions
	3611756231, // World
	4035770216, // Solo Ops
	1137601706, // Fireteam Ops
	2345012294, // Arena Ops
	2266106659, // Pinnacle Ops
	1066703997, // Crucible Ops
	3136842345, // Trials of Osiris
	2472648659, // Iron Banner
	760362358,  // Gambit Ops
	3923922331, // Onslaught
	4007987977, // Sparrow Racing League
}

// attunementSuffix ends the name of each vendor of the Attunement screen,
// such as "Solo Ops Attunement".
const attunementSuffix = " Attunement"

// Attunement is one vendor of the Attunement screen of the game, which
// covers the loot pool of one activity type. Activity names the activity
// type, such as "Solo Ops". Attuned holds the sales that the account is
// attuned to, and it is empty when the account has no attunement for the
// activity type. Hash is the hash of the vendor, and Disabled marks a
// vendor that Bungie reports as not accessible.
type Attunement struct {
	Activity string
	Attuned  []Sale
	Hash     uint32
	Disabled bool
}

// Attunements returns the vendors of the Attunement screen among vendors,
// in the order of the screen. It skips each vendor of the screen that
// vendors does not hold. A sale counts as attuned when Bungie sets its
// Owned flag, as [Sale] describes.
func Attunements(vendors []Vendor) []Attunement {
	byHash := make(map[uint32]Vendor, len(vendors))
	for _, v := range vendors {
		byHash[v.Hash] = v
	}

	var out []Attunement

	for _, hash := range attunementVendors {
		v, ok := byHash[hash]
		if !ok {
			continue
		}

		a := Attunement{
			Activity: strings.TrimSuffix(v.Name, attunementSuffix),
			Hash:     v.Hash,
			Disabled: v.Disabled,
		}

		for _, group := range v.Groups {
			for _, sale := range group.Sales {
				if sale.Owned {
					a.Attuned = append(a.Attuned, sale)
				}
			}
		}

		out = append(out, a)
	}

	return out
}
