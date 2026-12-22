package inventory

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/mcp-destiny/bungie"
	"go.jacobcolvin.com/dotfiles/tools/mcp-destiny/bungietest"
	"go.jacobcolvin.com/dotfiles/tools/mcp-destiny/definitions"
	"go.jacobcolvin.com/dotfiles/tools/mcp-destiny/definitionstest"
)

// Plugs of the fixture definitions, and of the subclass that
// [subclassDefs] adds to them.
var (
	plugExplosivePayload  = Plug{Name: "Explosive Payload", Type: "Trait", Hash: 900}
	plugRampage           = Plug{Name: "Rampage", Type: "Trait", Hash: 903}
	plugKillClip          = Plug{Name: "Kill Clip", Type: "Trait", Hash: 904}
	plugKillClipEnhanced  = Plug{Name: "Kill Clip", Type: "Enhanced Trait", Hash: 905}
	plugChillClip         = Plug{Name: "Chill Clip", Type: "Trait", Hash: 906}
	plugChillClipEnhanced = Plug{Name: "Chill Clip", Type: "Enhanced Trait", Hash: 908}

	plugSilenceAndSquall   = Plug{Name: "Silence and Squall", Type: "Prismatic Super", Hash: 810}
	plugStormsEdge         = Plug{Name: "Storm's Edge", Type: "Prismatic Super", Hash: 811}
	plugStylishExecutioner = aspectPlug("Stylish Executioner", 2, 820)
	plugWintersShroud      = aspectPlug("Winter's Shroud", 2, 821)
	plugAscension          = aspectPlug("Ascension", 3, 822)
	plugThreadedSpecter    = aspectPlug("Threaded Specter", 2, 823)
	plugEmptyAspect        = Plug{Name: "Empty Aspect Socket", Hash: 829}
	plugFacetOfProtection  = Plug{Name: "Facet of Protection", Type: "Prismatic Fragment", Hash: 830}
	plugFacetOfCourage     = Plug{Name: "Facet of Courage", Type: "Prismatic Fragment", Hash: 831}
	plugFacetOfDominance   = Plug{Name: "Facet of Dominance", Type: "Prismatic Fragment", Hash: 832}
	plugEmptyFragment      = Plug{Name: "Empty Fragment Socket", Hash: 839}
	subclassSuperPlugs     = []Plug{plugSilenceAndSquall, plugStormsEdge}
	subclassAspectPlugs    = []Plug{plugStylishExecutioner, plugWintersShroud, plugAscension}
	subclassFragmentPlugs  = []Plug{plugFacetOfProtection, plugFacetOfCourage}

	// Plugs of the armor mods that [armorDefs] adds to the fixture
	// definitions.
	plugEmptyGeneralMod   = Plug{Name: "Empty Mod Socket", Type: "General Armor Mod", Hash: 1100}
	plugHealthMod         = Plug{Name: "Health Mod", Type: "General Armor Mod", EnergyCost: 3, Hash: 1101}
	plugMinorHealthMod    = Plug{Name: "Minor Health Mod", Type: "General Armor Mod", EnergyCost: 1, Hash: 1102}
	plugEmptyHelmetMod    = Plug{Name: "Empty Mod Socket", Type: "Helmet Armor Mod", Hash: 1110}
	plugKineticSiphon     = Plug{Name: "Kinetic Siphon", Type: "Helmet Armor Mod", EnergyCost: 2, Hash: 1111}
	plugStasisSiphon      = Plug{Name: "Stasis Siphon", Type: "Helmet Armor Mod", EnergyCost: 3, Hash: 1112}
	plugStasisSiphonCheap = Plug{Name: "Stasis Siphon", Type: "Helmet Armor Mod", EnergyCost: 1, Hash: 1113}
	plugHeavyAmmoFinder   = Plug{Name: "Heavy Ammo Finder", Type: "Helmet Armor Mod", EnergyCost: 3, Hash: 1114}
	plugDynamo            = Plug{Name: "Dynamo", Type: "Helmet Armor Mod", EnergyCost: 1, Hash: 1115}
	plugHandsOn           = Plug{Name: "Hands-On", Type: "Helmet Armor Mod", EnergyCost: 3, Hash: 1116}
	plugLockedHelmetMod   = Plug{Name: "Locked Armor Mod", Type: "Helmet Armor Mod", Hash: 1117}

	// Plugs of the artifact that [artifactDefs] adds to the fixture
	// definitions. The placeholder of an empty perk socket and the plug that
	// resets the artifact have no type, as in the Destiny definitions.
	plugResetArtifact   = Plug{Name: "Reset Artifact", Hash: 1200}
	plugEmptyArtifact   = Plug{Name: "Empty Artifact Mod", Hash: 1201}
	plugPowerFromPain   = Plug{Name: "Power from Pain", Type: "Artifact Perk", Hash: 1210}
	plugWindChill       = Plug{Name: "Wind Chill", Type: "Artifact Perk", Hash: 1211}
	plugKillingBreeze   = Plug{Name: "Killing Breeze", Type: "Artifact Perk", Hash: 1212}
	plugFrostRenewal    = Plug{Name: "Frost Renewal", Type: "Artifact Perk", Hash: 1220}
	plugHailTheStorm    = Plug{Name: "Hail The Storm", Type: "Artifact Perk", Hash: 1221}
	plugCurativeOrbs    = Plug{Name: "Curative Orbs", Type: "Artifact Perk", Hash: 1222}
	plugServedCold      = Plug{Name: "Served Cold", Type: "Artifact Perk", Hash: 1230}
	plugBrainFreeze     = Plug{Name: "Brain Freeze", Type: "Artifact Perk", Hash: 1231}
	artifactTier1Plugs  = []Plug{plugPowerFromPain, plugWindChill, plugKillingBreeze}
	artifactTier2Plugs  = append(slices.Clone(artifactTier1Plugs), plugFrostRenewal, plugHailTheStorm, plugCurativeOrbs)
	artifactTier3Plugs  = append(slices.Clone(artifactTier2Plugs), plugServedCold)
	artifactLockedPlugs = []Plug{plugBrainFreeze}
)

// aspectPlug returns the plug of an aspect of the subclass of
// [subclassDefs] that opens slots fragment sockets.
func aspectPlug(name string, slots int, hash uint32) Plug {
	return Plug{Name: name, Type: "Prismatic Hunter Aspect", FragmentSlots: slots, Hash: hash}
}

func TestPerksOf(t *testing.T) {
	t.Parallel()

	// Socket 0 holds a shader, so each perk keeps the index of its socket
	// rather than its position in the perk list. Socket 1 holds Explosive
	// Payload in every case. Socket 2 holds the plug in active, and plugs
	// is the JSON list of the reusable plugs of socket 2. want lists the
	// options of socket 2, and wantInsert lists every plug that Bungie
	// allows socket 2 to hold.
	tests := map[string]struct {
		plugs      string
		want       []Plug
		wantInsert []Plug
		active     Plug
	}{
		"options skip the active name, a duplicate, and an unknown plug": {
			active: plugKillClip,
			plugs: `[{"plugItemHash": 905, "canInsert": true}, {"plugItemHash": 906, "canInsert": true},
				{"plugItemHash": 999, "canInsert": true}, {"plugItemHash": 906, "canInsert": true}]`,
			want:       []Plug{plugChillClip},
			wantInsert: []Plug{plugKillClipEnhanced, plugChillClip, plugChillClip},
		},
		"enhanced variant after the base replaces it": {
			active:     plugKillClip,
			plugs:      `[{"plugItemHash": 906, "canInsert": true}, {"plugItemHash": 908, "canInsert": true}]`,
			want:       []Plug{plugChillClipEnhanced},
			wantInsert: []Plug{plugChillClip, plugChillClipEnhanced},
		},
		"base after the enhanced variant keeps the enhanced one": {
			active:     plugKillClip,
			plugs:      `[{"plugItemHash": 908, "canInsert": true}, {"plugItemHash": 906, "canInsert": true}]`,
			want:       []Plug{plugChillClipEnhanced},
			wantInsert: []Plug{plugChillClipEnhanced, plugChillClip},
		},
		"plug that bungie will not insert is left out": {
			active:     plugKillClip,
			plugs:      `[{"plugItemHash": 906, "canInsert": false}, {"plugItemHash": 903, "canInsert": true}]`,
			want:       []Plug{plugRampage},
			wantInsert: []Plug{plugRampage},
		},
		"enhanced variant that bungie will not insert leaves the base": {
			active:     plugKillClip,
			plugs:      `[{"plugItemHash": 908}, {"plugItemHash": 906, "canInsert": true}]`,
			want:       []Plug{plugChillClip},
			wantInsert: []Plug{plugChillClip},
		},
		"enhanced active perk offers the enhanced variant of each name": {
			active: plugKillClipEnhanced,
			plugs: `[{"plugItemHash": 904, "canInsert": true}, {"plugItemHash": 905, "canInsert": true},
				{"plugItemHash": 906, "canInsert": true}, {"plugItemHash": 908, "canInsert": true}]`,
			want:       []Plug{plugChillClipEnhanced},
			wantInsert: []Plug{plugKillClip, plugKillClipEnhanced, plugChillClip, plugChillClipEnhanced},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var profile bungie.Profile

			defs := definitionstest.Defs()

			require.NoError(t, json.Unmarshal(fmt.Appendf(nil, `{"itemComponents": {
				"sockets": {"data": {"7": {"sockets": [
					{"plugHash": 902, "isVisible": true},
					{"plugHash": 900, "isVisible": true},
					{"plugHash": %d, "isVisible": true}
				]}}},
				"reusablePlugs": {"data": {"7": {"plugs": {
					"1": [{"plugItemHash": 900, "canInsert": true}, {"plugItemHash": 903, "canInsert": true}],
					"2": %s
				}}}}
			}}`, tc.active.Hash, tc.plugs), &profile))

			assert.Equal(t, []Perk{
				{
					Plug:    plugExplosivePayload,
					Options: []Plug{plugRampage},
					Plugs:   []Plug{plugExplosivePayload, plugRampage},
					Socket:  1,
				},
				{Plug: tc.active, Options: tc.want, Plugs: tc.wantInsert, Socket: 2},
			}, perksOf(&profile, defs, defs.Items[100], bungie.ProfileItem{InstanceID: "7", Hash: 100}, ""))
		})
	}
}

func TestPerksOfCosmetic(t *testing.T) {
	t.Parallel()

	defs := definitionstest.Defs()
	defs.Items[940] = definitions.ItemDef{
		Name:     "Iron Truage Casque",
		TypeName: "Helmet",
		ItemType: bungie.ItemTypeArmor,
	}
	defs.Items[941] = definitions.ItemDef{Name: "Kill Tracker", ItemType: bungie.ItemTypePlug}

	// Socket 0 of the item holds the plug of each case and can hold only
	// that plug. Socket 1 holds Explosive Payload. Item 100 is a weapon,
	// and item 200 is a helmet.
	tests := map[string]struct {
		item uint32
		plug uint32
	}{
		"shader":            {item: 100, plug: 902},
		"untyped tracker":   {item: 100, plug: 941},
		"armor appearance":  {item: 200, plug: 940},
		"weapon appearance": {item: 100, plug: 102},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var profile bungie.Profile

			require.NoError(t, json.Unmarshal(fmt.Appendf(nil, `{"itemComponents": {
				"sockets": {"data": {"7": {"sockets": [
					{"plugHash": %[1]d, "isVisible": true, "isEnabled": true},
					{"plugHash": 900, "isVisible": true, "isEnabled": true}
				]}}},
				"reusablePlugs": {"data": {"7": {"plugs": {
					"0": [{"plugItemHash": %[1]d, "canInsert": true}]
				}}}}
			}}`, tc.plug), &profile))

			assert.Equal(t, []Perk{{Plug: plugExplosivePayload, Socket: 1}},
				perksOf(&profile, defs, defs.Items[tc.item], bungie.ProfileItem{InstanceID: "7", Hash: tc.item}, ""),
				"the perks leave out a socket whose plug changes only how the item looks")
		})
	}
}

// subclassDefs returns the fixture definitions with the subclass
// Prismatic Hunter, item 800, and the plugs of its sockets. Socket 0
// takes a super from plug set 60. Sockets 1 and 2 take aspects from plug
// set 61, and sockets 3 and 4 take fragments from plug set 62. Socket 5
// has no plug set. The definitions lack the aspect 824. The placeholders
// of empty sockets have no type, as in the Destiny definitions.
func subclassDefs() *definitions.Defs {
	defs := definitionstest.Defs()

	defs.Items[800] = definitions.ItemDef{
		Name:       "Prismatic Hunter",
		TypeName:   "Hunter Subclass",
		Bucket:     bungie.BucketSubclass,
		ItemType:   16,
		ClassType:  bungie.ClassHunter,
		Equippable: true,
	}

	for _, plug := range []Plug{
		plugSilenceAndSquall, plugStormsEdge,
		plugStylishExecutioner, plugWintersShroud, plugAscension, plugThreadedSpecter, plugEmptyAspect,
		plugFacetOfProtection, plugFacetOfCourage, plugFacetOfDominance, plugEmptyFragment,
	} {
		defs.Items[plug.Hash] = definitions.ItemDef{
			Name:          plug.Name,
			TypeName:      plug.Type,
			ItemType:      bungie.ItemTypePlug,
			ClassType:     bungie.ClassHunter,
			FragmentSlots: plug.FragmentSlots,
		}
	}

	// The Destiny definitions give each fragment an energy cost of 1,
	// though a fragment takes no armor energy. The perks of a subclass
	// leave the cost out.
	for _, plug := range []Plug{plugFacetOfProtection, plugFacetOfCourage, plugFacetOfDominance} {
		def := defs.Items[plug.Hash]
		def.EnergyCost = 1
		defs.Items[plug.Hash] = def
	}

	defs.Sockets = map[uint32][]uint32{800: {60, 61, 61, 62, 62, 0}}

	return defs
}

// subclassInstance is the instance id of the subclass of
// [subclassProfileJSON].
const subclassInstance = "8"

// subclassProfileJSON is a profile in which the hunter c1 holds the
// subclass of [subclassDefs] as instance 8. Socket 4 is an empty fragment
// socket, and socket 5 holds a shader. Every socket is open.
//
// The profile lists the supers and the aspects with the profile, and the
// fragments with the profile and with each character. Each plug set
// lists the placeholder of its empty socket with canInsert set. Bungie
// reports the aspect Threaded Specter as locked. The
// profile also reports Facet of Courage as locked, from the view of
// another character, but c1 lists it as unlocked.
const subclassProfileJSON = `{
	"itemComponents": {"sockets": {"data": {"8": {"sockets": [
		{"plugHash": 810, "isVisible": true, "isEnabled": true},
		{"plugHash": 820, "isVisible": true, "isEnabled": true},
		{"plugHash": 821, "isVisible": true, "isEnabled": true},
		{"plugHash": 830, "isVisible": true, "isEnabled": true},
		{"plugHash": 839, "isVisible": true, "isEnabled": true},
		{"plugHash": 902, "isVisible": true, "isEnabled": true}
	]}}}},
	"profilePlugSets": {"data": {"plugs": {
		"60": [{"plugItemHash": 810, "canInsert": true}, {"plugItemHash": 811, "canInsert": true}],
		"61": [{"plugItemHash": 829, "canInsert": true}, {"plugItemHash": 820, "canInsert": true},
			{"plugItemHash": 821, "canInsert": true}, {"plugItemHash": 822, "canInsert": true},
			{"plugItemHash": 823, "canInsert": false}, {"plugItemHash": 824, "canInsert": true}],
		"62": [{"plugItemHash": 831, "canInsert": false}]
	}}},
	"characterPlugSets": {"data": {
		"c1": {"plugs": {"62": [{"plugItemHash": 839, "canInsert": true}, {"plugItemHash": 830, "canInsert": true},
			{"plugItemHash": 831, "canInsert": true}]}},
		"c2": {"plugs": {"62": [{"plugItemHash": 832, "canInsert": true}]}}
	}}
}`

// subclassProfile decodes [subclassProfileJSON] and then puts the plug
// with the hash sockets[i] into socket i of the subclass. It also closes
// each socket of the subclass whose index closed lists.
func subclassProfile(t *testing.T, sockets map[int]uint32, closed []int) *bungie.Profile {
	t.Helper()

	var profile bungie.Profile

	require.NoError(t, json.Unmarshal([]byte(subclassProfileJSON), &profile))

	state := profile.ItemComponents.Sockets.Data[subclassInstance].Sockets

	for i, hash := range sockets {
		state[i].PlugHash = hash
	}

	for _, i := range closed {
		state[i].IsEnabled = false
	}

	return &profile
}

func TestPerksOfSubclass(t *testing.T) {
	t.Parallel()

	subclass := subclassDefs().Items[800]
	other := subclass
	other.Bucket = bungie.BucketKinetic

	super := Perk{
		Plug:      plugSilenceAndSquall,
		Options:   []Plug{plugStormsEdge},
		Plugs:     subclassSuperPlugs,
		Socket:    0,
		PlugSet:   60,
		Exclusive: true,
	}

	// aspect returns the perk of the aspect socket socket that holds
	// active. Bungie reports Threaded Specter as locked in every aspect
	// socket.
	aspect := func(socket int, active Plug, options ...Plug) Perk {
		return Perk{
			Plug:        active,
			Options:     options,
			Locked:      []Plug{plugThreadedSpecter},
			Plugs:       subclassAspectPlugs,
			LockedPlugs: []Plug{plugThreadedSpecter},
			Socket:      socket,
			PlugSet:     61,
			Exclusive:   true,
		}
	}

	// fragment returns the perk of the fragment socket socket that holds
	// active. The profile reports Facet of Courage as locked in every
	// fragment socket.
	fragment := func(socket int, active Plug, plugs, options, locked []Plug) Perk {
		return Perk{
			Plug:        active,
			Options:     options,
			Locked:      locked,
			Plugs:       plugs,
			LockedPlugs: []Plug{plugFacetOfCourage},
			Socket:      socket,
			PlugSet:     62,
			Exclusive:   true,
		}
	}

	tests := map[string]struct {
		sockets map[int]uint32
		def     definitions.ItemDef
		owner   string
		closed  []int
		want    []Perk
	}{
		// Each aspect socket leaves out the aspect that the other one
		// holds. Threaded Specter follows the swaps as locked. The aspect
		// 824 is absent, because the definitions lack it. Facet of
		// Courage counts as unlocked, because c1 lists it so. The empty
		// fragment socket offers the fragments that socket 3 does not
		// hold, and the shader socket does not hold a perk. No socket
		// offers a placeholder.
		"subclass offers the unlocked plugs of each plug set": {
			def:   subclass,
			owner: bungietest.HunterID,
			want: []Perk{
				super,
				aspect(1, plugStylishExecutioner, plugAscension),
				aspect(2, plugWintersShroud, plugAscension),
				fragment(3, plugFacetOfProtection, subclassFragmentPlugs, []Plug{plugFacetOfCourage}, nil),
				fragment(4, plugEmptyFragment, subclassFragmentPlugs, []Plug{plugFacetOfCourage}, nil),
			},
		},
		// The profile reports Facet of Courage as locked, and c2 does not
		// list it, so the fragment sockets of c2 list it as locked.
		"fragments come from the plug sets of the owner": {
			def:   subclass,
			owner: bungietest.TitanID,
			want: []Perk{
				super,
				aspect(1, plugStylishExecutioner, plugAscension),
				aspect(2, plugWintersShroud, plugAscension),
				fragment(3, plugFacetOfProtection, []Plug{plugFacetOfDominance},
					[]Plug{plugFacetOfDominance}, []Plug{plugFacetOfCourage}),
				fragment(4, plugEmptyFragment, []Plug{plugFacetOfDominance},
					[]Plug{plugFacetOfDominance}, []Plug{plugFacetOfCourage}),
			},
		},
		"empty sockets offer the plugs that fill them": {
			sockets: map[int]uint32{2: plugEmptyAspect.Hash, 3: plugEmptyFragment.Hash},
			def:     subclass,
			owner:   bungietest.HunterID,
			want: []Perk{
				super,
				aspect(1, plugStylishExecutioner, plugWintersShroud, plugAscension),
				aspect(2, plugEmptyAspect, plugWintersShroud, plugAscension),
				fragment(3, plugEmptyFragment, subclassFragmentPlugs, subclassFragmentPlugs, nil),
				fragment(4, plugEmptyFragment, subclassFragmentPlugs, subclassFragmentPlugs, nil),
			},
		},
		// Both fragment sockets hold the same placeholder, but only socket
		// 3 is open. The closed socket 4 is absent, and the open socket
		// offers every fragment.
		"closed empty socket stays out": {
			sockets: map[int]uint32{3: plugEmptyFragment.Hash},
			def:     subclass,
			owner:   bungietest.HunterID,
			closed:  []int{4},
			want: []Perk{
				super,
				aspect(1, plugStylishExecutioner, plugAscension),
				aspect(2, plugWintersShroud, plugAscension),
				fragment(3, plugEmptyFragment, subclassFragmentPlugs, subclassFragmentPlugs, nil),
			},
		},
		// An aspect change closed socket 4, which still holds Facet of
		// Courage. The game does not apply it there, so socket 4 is
		// absent, and the open socket 3 offers Facet of Courage.
		"closed socket that holds a fragment stays out": {
			sockets: map[int]uint32{3: plugEmptyFragment.Hash, 4: plugFacetOfCourage.Hash},
			def:     subclass,
			owner:   bungietest.HunterID,
			closed:  []int{4},
			want: []Perk{
				super,
				aspect(1, plugStylishExecutioner, plugAscension),
				aspect(2, plugWintersShroud, plugAscension),
				fragment(3, plugEmptyFragment, subclassFragmentPlugs, subclassFragmentPlugs, nil),
			},
		},
		// Only a subclass reads the plug sets, so an item of another
		// bucket offers a swap only from its reusable plugs. It leaves out
		// each empty socket.
		"item outside the subclass bucket does not read a plug set": {
			def:   other,
			owner: bungietest.HunterID,
			want: []Perk{
				{Plug: plugSilenceAndSquall, Socket: 0},
				{Plug: plugStylishExecutioner, Socket: 1},
				{Plug: plugWintersShroud, Socket: 2},
				{Plug: plugFacetOfProtection, Socket: 3},
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			profile := subclassProfile(t, tc.sockets, tc.closed)
			pi := bungie.ProfileItem{InstanceID: subclassInstance, Hash: 800}

			assert.Equal(t, tc.want, perksOf(profile, subclassDefs(), tc.def, pi, tc.owner))
		})
	}
}

func TestSetPerkSubclass(t *testing.T) {
	t.Parallel()

	// Each case sets the perk of the subclass of [subclassProfileJSON],
	// after it puts the plug with the hash sockets[i] into socket i and
	// closes each socket that closed lists. The
	// character owner holds the subclass, and the hunter c1 holds it when
	// owner is empty. The perks of the subclass are the super, the two
	// aspects, and the two fragments. wantOptions and wantLocked list the
	// names of the options and of the locked plugs of each perk after the
	// call. A case that does not change the subclass on c1 expects active,
	// options, and locked, the names before any change.
	active := []string{
		"Silence and Squall", "Stylish Executioner", "Winter's Shroud", "Facet of Protection", "Empty Fragment Socket",
	}
	options := [][]string{{"Storm's Edge"}, {"Ascension"}, {"Ascension"}, {"Facet of Courage"}, {"Facet of Courage"}}
	locked := [][]string{{}, {"Threaded Specter"}, {"Threaded Specter"}, {}, {}}

	tests := map[string]struct {
		sockets     map[int]uint32
		owner       string
		closed      []int
		perk        string
		replace     string
		fail        string
		err         error
		wantErr     string
		want        []string
		wantActive  []string
		wantOptions [][]string
		wantLocked  [][]string
	}{
		"aspect that the other aspect socket holds": {
			perk:    "Winter's Shroud",
			replace: "Stylish Executioner",
			err:     ErrPerk,
			wantErr: `no socket of Prismatic Hunter that holds Stylish Executioner can swap to "Winter's Shroud". ` +
				"Sockets that can swap: Stylish Executioner (can swap to Ascension; Bungie reports as locked: Threaded Specter)",
			wantActive:  active,
			wantOptions: options,
			wantLocked:  locked,
		},
		// c2 lists only Facet of Dominance as unlocked, and socket 4 holds
		// it. Socket 3 then does not offer any swap, but the error still
		// names the fragment that Bungie reports as locked, because
		// set_perk tries that fragment too.
		"fragment socket with only locked plugs": {
			sockets: map[int]uint32{4: plugFacetOfDominance.Hash},
			owner:   bungietest.TitanID,
			perk:    "Facet of Joy",
			replace: "Facet of Protection",
			err:     ErrPerk,
			wantErr: `no socket of Prismatic Hunter that holds Facet of Protection can swap to "Facet of Joy". ` +
				"Sockets that can swap: Facet of Protection (Bungie reports as locked: Facet of Courage)",
			wantActive: []string{
				"Silence and Squall",
				"Stylish Executioner",
				"Winter's Shroud",
				"Facet of Protection",
				"Facet of Dominance",
			},
			wantOptions: [][]string{{"Storm's Edge"}, {"Ascension"}, {"Ascension"}, {}, {}},
			wantLocked: [][]string{
				{}, {"Threaded Specter"}, {"Threaded Specter"}, {"Facet of Courage"}, {"Facet of Courage"},
			},
		},
		// Both aspect sockets then offer the replaced aspect, and neither
		// offers the aspect that the other one holds.
		"aspect swap": {
			perk:    "Ascension",
			replace: "Stylish Executioner",
			want:    []string{"insert 822 into socket 1 of 8 on c1"},
			wantActive: []string{
				"Silence and Squall", "Ascension", "Winter's Shroud", "Facet of Protection", "Empty Fragment Socket",
			},
			wantOptions: [][]string{
				{"Storm's Edge"},
				{"Stylish Executioner"},
				{"Stylish Executioner"},
				{"Facet of Courage"},
				{"Facet of Courage"},
			},
			wantLocked: locked,
		},
		// Bungie can report an owned aspect as locked, so the tool sends
		// the insert, and Bungie accepts it.
		"aspect that Bungie reports as locked": {
			perk:    "threaded specter",
			replace: "Winter's Shroud",
			want:    []string{"insert 823 into socket 2 of 8 on c1"},
			wantActive: []string{
				"Silence and Squall",
				"Stylish Executioner",
				"Threaded Specter",
				"Facet of Protection",
				"Empty Fragment Socket",
			},
			wantOptions: [][]string{
				{"Storm's Edge"},
				{"Winter's Shroud", "Ascension"},
				{"Winter's Shroud", "Ascension"},
				{"Facet of Courage"},
				{"Facet of Courage"},
			},
			wantLocked: [][]string{{}, {}, {}, {}, {}},
		},
		"aspect that Bungie refuses": {
			perk:        "Threaded Specter",
			replace:     "Winter's Shroud",
			fail:        "insert 823 into socket 2 of 8 on c1",
			err:         bungietest.ErrStep,
			wantErr:     "inserting Threaded Specter: step refused",
			wantActive:  active,
			wantOptions: options,
			wantLocked:  locked,
		},
		"fragment that a full and an empty socket can take": {
			perk: "Facet of Courage",
			err:  ErrPerk,
			wantErr: "2 sockets of Prismatic Hunter can swap to Facet of Courage, " +
				"so pass replace with the active perk of one: Facet of Protection, Empty Fragment Socket",
			wantActive:  active,
			wantOptions: options,
			wantLocked:  locked,
		},
		"fragment into the empty fragment socket": {
			perk:    "Facet of Courage",
			replace: "Empty Fragment Socket",
			want:    []string{"insert 831 into socket 4 of 8 on c1"},
			wantActive: []string{
				"Silence and Squall",
				"Stylish Executioner",
				"Winter's Shroud",
				"Facet of Protection",
				"Facet of Courage",
			},
			wantOptions: [][]string{{"Storm's Edge"}, {"Ascension"}, {"Ascension"}, {}, {}},
			wantLocked:  locked,
		},
		// Both fragment sockets are empty, so the tool inserts the fragment
		// into the first of them.
		"fragment into the first of two empty fragment sockets": {
			sockets: map[int]uint32{3: plugEmptyFragment.Hash},
			perk:    "Facet of Courage",
			want:    []string{"insert 831 into socket 3 of 8 on c1"},
			wantActive: []string{
				"Silence and Squall",
				"Stylish Executioner",
				"Winter's Shroud",
				"Facet of Courage",
				"Empty Fragment Socket",
			},
			wantOptions: [][]string{
				{"Storm's Edge"}, {"Ascension"}, {"Ascension"}, {"Facet of Protection"}, {"Facet of Protection"},
			},
			wantLocked: locked,
		},
		"aspect into the empty aspect socket": {
			sockets: map[int]uint32{2: plugEmptyAspect.Hash},
			perk:    "Ascension",
			replace: "Empty Aspect Socket",
			want:    []string{"insert 822 into socket 2 of 8 on c1"},
			wantActive: []string{
				"Silence and Squall",
				"Stylish Executioner",
				"Ascension",
				"Facet of Protection",
				"Empty Fragment Socket",
			},
			wantOptions: [][]string{
				{"Storm's Edge"}, {"Winter's Shroud"}, {"Winter's Shroud"}, {"Facet of Courage"}, {"Facet of Courage"},
			},
			wantLocked: locked,
		},
		// The aspects open only socket 3 of the fragment sockets, so the
		// closed socket 4 is not a perk, and the tool does not send an
		// insert.
		"fragment into the closed fragment socket": {
			closed:  []int{4},
			perk:    "Facet of Courage",
			replace: "Empty Fragment Socket",
			err:     ErrPerk,
			wantErr: `Prismatic Hunter has no active perk named "Empty Fragment Socket". ` +
				"Its perks are Silence and Squall, Stylish Executioner, Winter's Shroud, Facet of Protection",
			wantActive:  active[:4],
			wantOptions: options[:4],
			wantLocked:  locked[:4],
		},
		// Both fragment sockets are empty, but socket 3 is closed, so the
		// tool inserts the fragment into socket 4.
		"fragment into the open one of two empty fragment sockets": {
			sockets: map[int]uint32{3: plugEmptyFragment.Hash},
			closed:  []int{3},
			perk:    "Facet of Courage",
			want:    []string{"insert 831 into socket 4 of 8 on c1"},
			wantActive: []string{
				"Silence and Squall",
				"Stylish Executioner",
				"Winter's Shroud",
				"Facet of Courage",
			},
			wantOptions: [][]string{{"Storm's Edge"}, {"Ascension"}, {"Ascension"}, {"Facet of Protection"}},
			wantLocked:  locked[:4],
		},
		// The closed socket 4 holds Facet of Courage, which the game does
		// not apply there, so the tool inserts the fragment into the open
		// socket 3.
		"fragment that a closed socket holds": {
			sockets: map[int]uint32{3: plugEmptyFragment.Hash, 4: plugFacetOfCourage.Hash},
			closed:  []int{4},
			perk:    "Facet of Courage",
			replace: "Empty Fragment Socket",
			want:    []string{"insert 831 into socket 3 of 8 on c1"},
			wantActive: []string{
				"Silence and Squall",
				"Stylish Executioner",
				"Winter's Shroud",
				"Facet of Courage",
			},
			wantOptions: [][]string{{"Storm's Edge"}, {"Ascension"}, {"Ascension"}, {"Facet of Protection"}},
			wantLocked:  locked[:4],
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			owner := tc.owner
			if owner == "" {
				owner = bungietest.HunterID
			}

			pi := bungie.ProfileItem{InstanceID: subclassInstance, Hash: 800}
			item := NewItem(subclassProfile(t, tc.sockets, tc.closed), subclassDefs(), pi, owner, true)
			s := fixtureSnapshot(t)
			mover := &bungietest.StepMover{Fail: tc.fail}

			_, _, err := s.SetPerk(t.Context(), mover, item, tc.perk, tc.replace)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				assert.Contains(t, err.Error(), tc.wantErr)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, tc.want, mover.Steps)

			var gotActive []string

			gotOptions := make([][]string, 0, len(item.Perks))
			gotLocked := make([][]string, 0, len(item.Perks))

			for _, perk := range item.Perks {
				gotActive = append(gotActive, perk.Name)
				gotOptions = append(gotOptions, perk.OptionNames())
				gotLocked = append(gotLocked, perk.LockedNames())
			}

			assert.Equal(t, tc.wantActive, gotActive)
			assert.Equal(t, tc.wantOptions, gotOptions)
			assert.Equal(t, tc.wantLocked, gotLocked)
		})
	}
}

func TestSetPerk(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err          error
		setup        func(*Item)
		id           string
		owner        string
		perk         string
		replace      string
		fail         string
		wantErr      string
		wantFrom     string
		wantTo       string
		want         []string
		wantActive   []string
		noCharacters bool
	}{
		"vault item names the most recently played character": {
			id:         "1001",
			perk:       "rampage",
			want:       []string{"insert 903 into socket 0 of 1001 on c1"},
			wantFrom:   "Explosive Payload",
			wantTo:     "Rampage",
			wantActive: []string{"Rampage", "Firefly"},
		},
		"character item names the character that holds it": {
			id:         "1001",
			owner:      bungietest.TitanID,
			perk:       "Rampage",
			want:       []string{"insert 903 into socket 0 of 1001 on c2"},
			wantFrom:   "Explosive Payload",
			wantTo:     "Rampage",
			wantActive: []string{"Rampage", "Firefly"},
		},
		"perk and replace with accents": {
			id:         "1001",
			perk:       "Rámpage",
			replace:    "EXPLÓSIVE PAYLOAD",
			want:       []string{"insert 903 into socket 0 of 1001 on c1"},
			wantFrom:   "Explosive Payload",
			wantTo:     "Rampage",
			wantActive: []string{"Rampage", "Firefly"},
		},
		"perk and replace with digits for letters": {
			id:         "1001",
			perk:       "Rampag3",
			replace:    "EXPL0S1VE PAYL0AD",
			want:       []string{"insert 903 into socket 0 of 1001 on c1"},
			wantFrom:   "Explosive Payload",
			wantTo:     "Rampage",
			wantActive: []string{"Rampage", "Firefly"},
		},
		"active perk with a digit for a letter sends no request": {
			id:         "1001",
			perk:       "F1refly",
			wantFrom:   "Firefly",
			wantTo:     "Firefly",
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
		"perk in letters before a perk with a digit": {
			id: "1001",
			// The second socket can swap to a perk that differs from Rampage
			// only in a digit that stands for a letter.
			setup: func(item *Item) {
				item.Perks[1].Options = []Plug{{Name: "Rampag3", Type: "Trait", Hash: 950}}
			},
			perk:       "rampage",
			want:       []string{"insert 903 into socket 0 of 1001 on c1"},
			wantFrom:   "Explosive Payload",
			wantTo:     "Rampage",
			wantActive: []string{"Rampage", "Firefly"},
		},
		"perk with a digit before a perk in letters": {
			id: "1001",
			setup: func(item *Item) {
				item.Perks[1].Options = []Plug{{Name: "Rampag3", Type: "Trait", Hash: 950}}
				item.Perks[1].Socket = 3
			},
			perk:       "RAMPAG3",
			want:       []string{"insert 950 into socket 3 of 1001 on c1"},
			wantFrom:   "Firefly",
			wantTo:     "Rampag3",
			wantActive: []string{"Explosive Payload", "Rampag3"},
		},
		"perks that differ only in a digit and a letter": {
			id: "1001",
			setup: func(item *Item) {
				item.Perks[1].Options = []Plug{{Name: "Rampag3", Type: "Trait", Hash: 950}}
			},
			perk:       "rampa9e",
			err:        ErrPerk,
			wantErr:    "2 sockets of Fatebringer can swap to Rampage, so pass replace with the active perk of one: Explosive Payload, Firefly",
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
		"replace in letters before an active perk with a digit": {
			id: "1001",
			// Both sockets can swap to Rampage, and their active perks differ
			// only in a digit that stands for a letter.
			setup: func(item *Item) {
				item.Perks[1].Plug = Plug{Name: "Expl0sive Payload", Type: "Trait", Hash: 951}
				item.Perks[1].Options = []Plug{plugRampage}
			},
			perk:       "Rampage",
			replace:    "explosive payload",
			want:       []string{"insert 903 into socket 0 of 1001 on c1"},
			wantFrom:   "Explosive Payload",
			wantTo:     "Rampage",
			wantActive: []string{"Rampage", "Expl0sive Payload"},
		},
		"active perk sends no request": {
			id:         "1001",
			perk:       "EXPLOSIVE PAYLOAD",
			wantFrom:   "Explosive Payload",
			wantTo:     "Explosive Payload",
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
		"active perk with an accent sends no request": {
			id:         "1001",
			perk:       "EXPLÓSIVE PAYLOAD",
			wantFrom:   "Explosive Payload",
			wantTo:     "Explosive Payload",
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
		"replace that names the active perk sends no request": {
			id:         "1001",
			perk:       "Firefly",
			replace:    "FIREFLY",
			wantFrom:   "Firefly",
			wantTo:     "Firefly",
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
		"perk active in a socket that replace does not select": {
			id:         "1001",
			perk:       "Firefly",
			replace:    "Explosive Payload",
			err:        ErrPerk,
			wantErr:    `no socket of Fatebringer that holds Explosive Payload can swap to "Firefly". Sockets that can swap: Explosive Payload (can swap to Rampage)`,
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
		"replace selects one of two sockets": {
			id: "1001",
			// The second perk sits in socket 3, so the request must name the
			// socket index rather than the position in the perk list.
			setup: func(item *Item) {
				item.Perks[1].Options = []Plug{plugRampage}
				item.Perks[1].Socket = 3
			},
			perk:       "Rampage",
			replace:    "firefly",
			want:       []string{"insert 903 into socket 3 of 1001 on c1"},
			wantFrom:   "Firefly",
			wantTo:     "Rampage",
			wantActive: []string{"Explosive Payload", "Rampage"},
		},
		"two sockets can swap to the perk": {
			id:         "1001",
			setup:      func(item *Item) { item.Perks[1].Options = []Plug{plugRampage} },
			perk:       "Rampage",
			err:        ErrPerk,
			wantErr:    "2 sockets of Fatebringer can swap to Rampage, so pass replace with the active perk of one: Explosive Payload, Firefly",
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
		// SetPerk picks the first of several sockets only when they share
		// the plug set of a subclass. Two weapon sockets that hold one perk
		// therefore still ask for replace.
		"two sockets without a plug set hold one perk": {
			id: "1001",
			setup: func(item *Item) {
				item.Perks = []Perk{
					{Plug: plugRampage, Options: []Plug{plugKillClip}, Socket: 1},
					{Plug: plugRampage, Options: []Plug{plugKillClip}, Socket: 2},
				}
			},
			perk:       "Kill Clip",
			err:        ErrPerk,
			wantErr:    "2 sockets of Fatebringer can swap to Kill Clip, so pass replace with the active perk of one: Rampage, Rampage",
			wantActive: []string{"Rampage", "Rampage"},
		},
		"no socket can swap to the perk": {
			id:         "1001",
			perk:       "Kill Clip",
			err:        ErrPerk,
			wantErr:    `no socket of Fatebringer can swap to "Kill Clip". Sockets that can swap: Explosive Payload (can swap to Rampage)`,
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
		"replaced socket cannot swap": {
			id:         "1001",
			perk:       "Rampage",
			replace:    "Firefly",
			err:        ErrPerk,
			wantErr:    "no socket of Fatebringer that holds Firefly can swap its perk",
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
		"replace names no active perk": {
			id:         "1001",
			perk:       "Rampage",
			replace:    "Kill Clip",
			err:        ErrPerk,
			wantErr:    `Fatebringer has no active perk named "Kill Clip". Its perks are Explosive Payload, Firefly`,
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
		"item without perks": {
			id:      "1002",
			perk:    "Rampage",
			err:     ErrPerk,
			wantErr: "Gjallarhorn has no perks",
		},
		"account without a character": {
			id:           "1001",
			perk:         "Rampage",
			noCharacters: true,
			err:          ErrPerk,
			wantErr:      "the account has no character to name in the request",
			wantActive:   []string{"Explosive Payload", "Firefly"},
		},
		"bungie refuses": {
			id:         "1001",
			perk:       "Rampage",
			fail:       "insert 903 into socket 0 of 1001 on c1",
			err:        bungietest.ErrStep,
			wantErr:    "inserting Rampage: step refused",
			wantActive: []string{"Explosive Payload", "Firefly"},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := fixtureSnapshot(t)
			mover := &bungietest.StepMover{Fail: tc.fail}

			item, ok := s.Find(tc.id)
			require.True(t, ok)

			if tc.owner != "" {
				item.Owner = tc.owner
			}

			if tc.setup != nil {
				tc.setup(item)
			}

			if tc.noCharacters {
				s.Characters = nil
			}

			from, to, err := s.SetPerk(t.Context(), mover, item, tc.perk, tc.replace)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				assert.Contains(t, err.Error(), tc.wantErr)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, tc.wantFrom, from.Name)
			assert.Equal(t, tc.wantTo, to.Name)
			assert.Equal(t, tc.want, mover.Steps)

			var active []string

			for _, perk := range item.Perks {
				active = append(active, perk.Name)
			}

			assert.Equal(t, tc.wantActive, active)
		})
	}
}

func TestSetPerkRecordsTheSwap(t *testing.T) {
	t.Parallel()

	// Each case sets socket 0 of item 1001 to perk, or keeps the fixture
	// when perk is nil. It swaps the socket to "to" and then back to back.
	// want lists the options of the socket after the first swap, and
	// wantSteps lists the requests of both swaps.
	tests := map[string]struct {
		perk      *Perk
		to        string
		back      string
		want      []Plug
		wantSteps []string
		wantTo    Plug
		wantBack  Plug
	}{
		"replaced plug becomes an option": {
			to:        "Rampage",
			back:      "Explosive Payload",
			want:      []Plug{plugExplosivePayload},
			wantSteps: []string{"insert 903 into socket 0 of 1001 on c1", "insert 900 into socket 0 of 1001 on c1"},
			wantTo:    plugRampage,
			wantBack:  plugExplosivePayload,
		},
		"swap back from a base trait inserts the enhanced trait": {
			perk: &Perk{
				Plug:    plugKillClip,
				Options: []Plug{plugChillClipEnhanced},
				Plugs:   []Plug{plugKillClip, plugKillClipEnhanced, plugChillClip, plugChillClipEnhanced},
			},
			to:        "Chill Clip",
			back:      "Kill Clip",
			want:      []Plug{plugKillClipEnhanced},
			wantSteps: []string{"insert 908 into socket 0 of 1001 on c1", "insert 905 into socket 0 of 1001 on c1"},
			wantTo:    plugChillClipEnhanced,
			wantBack:  plugKillClipEnhanced,
		},
		"active plug that bungie will not insert does not become an option": {
			perk: &Perk{
				Plug:    plugKillClip,
				Options: []Plug{plugChillClip, plugRampage},
				Plugs:   []Plug{plugChillClip, plugRampage},
			},
			to:        "Chill Clip",
			back:      "Rampage",
			want:      []Plug{plugRampage},
			wantSteps: []string{"insert 906 into socket 0 of 1001 on c1", "insert 903 into socket 0 of 1001 on c1"},
			wantTo:    plugChillClip,
			wantBack:  plugRampage,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := fixtureSnapshot(t)
			mover := &bungietest.StepMover{}

			item, ok := s.Find("1001")
			require.True(t, ok)

			if tc.perk != nil {
				item.Perks[0] = *tc.perk
			}

			from := item.Perks[0].Plug

			before, to, err := s.SetPerk(t.Context(), mover, item, tc.to, "")
			require.NoError(t, err)
			assert.Equal(t, from, before)
			assert.Equal(t, tc.wantTo, to)
			assert.Equal(t, tc.wantTo, item.Perks[0].Plug)
			assert.Equal(
				t,
				tc.want,
				item.Perks[0].Options,
				"the options of the socket follow the rules of a profile fetch",
			)

			before, to, err = s.SetPerk(t.Context(), mover, item, tc.back, "")
			require.NoError(t, err)
			assert.Equal(t, tc.wantTo, before)
			assert.Equal(t, tc.wantBack, to)
			assert.Equal(t, tc.wantSteps, mover.Steps)
		})
	}
}

// armorInstance is the instance id of the helmet of [armorProfile].
const armorInstance = "1004"

// armorDefs returns the fixture definitions with the plugs of the armor
// mods. Socket 0 of the helmet Celestial Nighthawk, item 200, takes a
// general mod from plug set 70. Sockets 1, 2, and 3 take a helmet mod from
// plug set 71. Socket 4 has no plug set. The placeholders of empty mod
// sockets have the type of their socket, as in the Destiny definitions.
func armorDefs() *definitions.Defs {
	defs := definitionstest.Defs()

	for _, plug := range []Plug{
		plugEmptyGeneralMod, plugHealthMod, plugMinorHealthMod,
		plugEmptyHelmetMod, plugKineticSiphon, plugStasisSiphon, plugStasisSiphonCheap,
		plugHeavyAmmoFinder, plugDynamo, plugHandsOn, plugLockedHelmetMod,
	} {
		defs.Items[plug.Hash] = definitions.ItemDef{
			Name:       plug.Name,
			TypeName:   plug.Type,
			ItemType:   bungie.ItemTypePlug,
			ClassType:  bungie.ClassAny,
			EnergyCost: plug.EnergyCost,
		}
	}

	defs.Sockets = map[uint32][]uint32{200: {70, 71, 71, 71, 0}}

	return defs
}

// armorProfile returns the fixture profile in which the helmet 1004 holds
// Health Mod, Kinetic Siphon, an empty mod socket, Heavy Ammo Finder, and
// a shader. The mods take 8 of its 10 energy. The plug with the hash
// sockets[i] then fills socket i of the helmet.
//
// The profile lists the plug sets of the mods with the profile. Each plug
// set lists the placeholder of its empty socket with canInsert set.
// Bungie reports Hands-On as locked, and it allows the stand-in Locked
// Armor Mod. The helmet plug set lists Stasis Siphon at two energy costs.
// Bungie allows the cheaper one only when artifact is set.
func armorProfile(t *testing.T, sockets map[int]uint32, artifact bool) *bungie.Profile {
	t.Helper()

	plugSets := fmt.Sprintf(`"profilePlugSets": {"data": {"plugs": {
		"70": [{"plugItemHash": 1100, "canInsert": true}, {"plugItemHash": 1101, "canInsert": true},
			{"plugItemHash": 1102, "canInsert": true}],
		"71": [{"plugItemHash": 1110, "canInsert": true}, {"plugItemHash": 1111, "canInsert": true},
			{"plugItemHash": 1112, "canInsert": true}, {"plugItemHash": 1113, "canInsert": %t},
			{"plugItemHash": 1114, "canInsert": true}, {"plugItemHash": 1115, "canInsert": true},
			{"plugItemHash": 1116, "canInsert": false}, {"plugItemHash": 1117, "canInsert": true}]
	}}}, `, artifact)

	body := strings.Replace(bungietest.ProfileJSON, `"itemComponents": {`, plugSets+`"itemComponents": {`, 1)
	body = strings.Replace(body, `"isEquipped": true},`+"\n\t\t\t\"1005\"",
		`"isEquipped": true, "energy": {"energyCapacity": 10, "energyUsed": 8, "energyUnused": 2}},`+
			"\n\t\t\t\"1005\"", 1)
	body = strings.Replace(body, `"sockets": {"data": {`, `"sockets": {"data": {"1004": {"sockets": [
		{"plugHash": 1101, "isEnabled": true, "isVisible": true},
		{"plugHash": 1111, "isEnabled": true, "isVisible": true},
		{"plugHash": 1110, "isEnabled": true, "isVisible": true},
		{"plugHash": 1114, "isEnabled": true, "isVisible": true},
		{"plugHash": 902, "isEnabled": true, "isVisible": true}
	]}, `, 1)

	var profile bungie.Profile

	require.NoError(t, json.Unmarshal([]byte(body), &profile))

	state := profile.ItemComponents.Sockets.Data[armorInstance].Sockets
	require.Len(t, state, 5)
	require.NotNil(t, profile.ItemComponents.Instances.Data[armorInstance].Energy)

	for i, hash := range sockets {
		state[i].PlugHash = hash
	}

	return &profile
}

func TestPerksOfArmor(t *testing.T) {
	t.Parallel()

	helmetPlugs := []Plug{plugKineticSiphon, plugStasisSiphon, plugHeavyAmmoFinder, plugDynamo}
	general := Perk{
		Plug:    plugHealthMod,
		Options: []Plug{plugMinorHealthMod},
		Plugs:   []Plug{plugHealthMod, plugMinorHealthMod},
		Socket:  0,
		PlugSet: 70,
	}

	// helmet returns the perk of the helmet mod socket socket that holds
	// active, with the plugs that Bungie allows it to hold.
	helmet := func(socket int, active Plug, plugs []Plug, options ...Plug) Perk {
		return Perk{Plug: active, Options: options, Plugs: plugs, Socket: socket, PlugSet: 71}
	}

	tests := map[string]struct {
		defs     *definitions.Defs
		want     []Perk
		artifact bool
	}{
		// Socket 2 offers Kinetic Siphon and Heavy Ammo Finder, though
		// other sockets hold them, because a helmet can hold one mod
		// twice. No socket offers the locked Hands-On, the stand-in
		// Locked Armor Mod, or a placeholder. The shader socket does not
		// hold a perk.
		"armor offers the unlocked mods of each plug set": {
			defs: armorDefs(),
			want: []Perk{
				general,
				helmet(1, plugKineticSiphon, helmetPlugs, plugStasisSiphon, plugHeavyAmmoFinder, plugDynamo),
				helmet(2, plugEmptyHelmetMod, helmetPlugs,
					plugKineticSiphon, plugStasisSiphon, plugHeavyAmmoFinder, plugDynamo),
				helmet(3, plugHeavyAmmoFinder, helmetPlugs, plugKineticSiphon, plugStasisSiphon, plugDynamo),
			},
		},
		"name with two energy costs keeps the cheaper mod": {
			defs:     armorDefs(),
			artifact: true,
			want: func() []Perk {
				plugs := []Plug{
					plugKineticSiphon, plugStasisSiphon, plugStasisSiphonCheap, plugHeavyAmmoFinder, plugDynamo,
				}

				return []Perk{
					general,
					helmet(1, plugKineticSiphon, plugs, plugStasisSiphonCheap, plugHeavyAmmoFinder, plugDynamo),
					helmet(2, plugEmptyHelmetMod, plugs,
						plugKineticSiphon, plugStasisSiphonCheap, plugHeavyAmmoFinder, plugDynamo),
					helmet(3, plugHeavyAmmoFinder, plugs, plugKineticSiphon, plugStasisSiphonCheap, plugDynamo),
				}
			}(),
		},
		// Without a socket list, the mod sockets do not offer a swap, and the
		// empty mod socket does not count as a perk.
		"armor without a socket list does not read a plug set": {
			defs: func() *definitions.Defs {
				defs := armorDefs()
				defs.Sockets = nil

				return defs
			}(),
			want: []Perk{
				{Plug: plugHealthMod, Socket: 0},
				{Plug: plugKineticSiphon, Socket: 1},
				{Plug: plugHeavyAmmoFinder, Socket: 3},
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := NewSnapshot(armorProfile(t, nil, tc.artifact), tc.defs, bungietest.Now)

			item, ok := s.Find(armorInstance)
			require.True(t, ok)
			assert.Equal(t, tc.want, item.Perks)
			assert.Equal(t, &Energy{Capacity: 10, Used: 8}, item.Energy)
		})
	}
}

func TestSetPerkArmor(t *testing.T) {
	t.Parallel()

	// Each case sets a mod of the helmet of [armorProfile], after it puts
	// the plug with the hash sockets[i] into socket i. The helmet has 2 of
	// its 10 energy free, or 10 less used when used is set. wantUsed is the
	// energy that the mods of the helmet take after the call.
	tests := map[string]struct {
		sockets    map[int]uint32
		used       int
		err        error
		perk       string
		replace    string
		wantErr    string
		want       []string
		wantActive []string
		wantUsed   int
	}{
		"mod that fits the energy of the replaced mod": {
			perk:       "stasis siphon",
			replace:    "kinetic siphon",
			want:       []string{"insert 1112 into socket 1 of 1004 on c1"},
			wantActive: []string{"Health Mod", "Stasis Siphon", "Empty Mod Socket", "Heavy Ammo Finder"},
			wantUsed:   9,
		},
		"mod that costs less frees energy": {
			perk:       "Minor Health Mod",
			want:       []string{"insert 1102 into socket 0 of 1004 on c1"},
			wantActive: []string{"Minor Health Mod", "Kinetic Siphon", "Empty Mod Socket", "Heavy Ammo Finder"},
			wantUsed:   6,
		},
		"mod that another socket holds needs replace": {
			perk:       "Heavy Ammo Finder",
			wantActive: []string{"Health Mod", "Kinetic Siphon", "Empty Mod Socket", "Heavy Ammo Finder"},
			wantUsed:   8,
		},
		"replace adds a second copy of a mod": {
			perk:       "Heavy Ammo Finder",
			replace:    "Kinetic Siphon",
			want:       []string{"insert 1114 into socket 1 of 1004 on c1"},
			wantActive: []string{"Health Mod", "Heavy Ammo Finder", "Empty Mod Socket", "Heavy Ammo Finder"},
			wantUsed:   9,
		},
		"mod that does not fit an empty socket": {
			perk:       "Stasis Siphon",
			replace:    "Empty Mod Socket",
			err:        ErrPerk,
			wantErr:    "Stasis Siphon costs 3 energy, but Celestial Nighthawk has 2 of 10 energy free",
			wantActive: []string{"Health Mod", "Kinetic Siphon", "Empty Mod Socket", "Heavy Ammo Finder"},
			wantUsed:   8,
		},
		"mod that does not fit after the replaced mod leaves": {
			used:    10,
			perk:    "Stasis Siphon",
			replace: "Kinetic Siphon",
			err:     ErrPerk,
			wantErr: "Stasis Siphon costs 3 energy, but Celestial Nighthawk without Kinetic Siphon (2 energy) " +
				"has 2 of 10 energy free",
			wantActive: []string{"Health Mod", "Kinetic Siphon", "Empty Mod Socket", "Heavy Ammo Finder"},
			wantUsed:   10,
		},
		"empty sockets of one plug set take the mod in the first": {
			sockets:    map[int]uint32{3: plugEmptyHelmetMod.Hash},
			perk:       "Dynamo",
			replace:    "Empty Mod Socket",
			want:       []string{"insert 1115 into socket 2 of 1004 on c1"},
			wantActive: []string{"Health Mod", "Kinetic Siphon", "Dynamo", "Empty Mod Socket"},
			wantUsed:   9,
		},
		"locked mod": {
			perk:       "Hands-On",
			err:        ErrPerk,
			wantErr:    `no socket of Celestial Nighthawk can swap to "Hands-On"`,
			wantActive: []string{"Health Mod", "Kinetic Siphon", "Empty Mod Socket", "Heavy Ammo Finder"},
			wantUsed:   8,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := NewSnapshot(armorProfile(t, tc.sockets, false), armorDefs(), bungietest.Now)
			mover := &bungietest.StepMover{}

			item, ok := s.Find(armorInstance)
			require.True(t, ok)

			if tc.used != 0 {
				item.Energy.Used = tc.used
			}

			_, _, err := s.SetPerk(t.Context(), mover, item, tc.perk, tc.replace)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				assert.Contains(t, err.Error(), tc.wantErr)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, tc.want, mover.Steps)
			assert.Equal(t, tc.wantActive, perkNames(item.Perks))
			assert.Equal(t, tc.wantUsed, item.Energy.Used)
		})
	}
}

// artifactDefs returns the fixture definitions with the artifact Slayer
// Baron Apothecary Satchel, item 850, and the plugs of its sockets. Like
// the artifacts of the game, it takes its perks from plug sets that share
// perks, but it has fewer sockets. Socket 0 takes only the Tier 1 perks
// of plug set 90. Socket 1 also takes the Tier 2 perks of plug set 91,
// and socket 2 takes the perks of all three tiers from plug set 92.
// Socket 3 takes only the plug that resets the artifact and the
// placeholder of plug set 93.
func artifactDefs() *definitions.Defs {
	defs := definitionstest.Defs()

	defs.Items[850] = definitions.ItemDef{
		Name:       "Slayer Baron Apothecary Satchel",
		TypeName:   "Artifact",
		Bucket:     bungie.BucketArtifacts,
		ClassType:  bungie.ClassAny,
		Equippable: true,
	}

	for _, plug := range slices.Concat(
		[]Plug{plugResetArtifact, plugEmptyArtifact}, artifactTier3Plugs, artifactLockedPlugs,
	) {
		defs.Items[plug.Hash] = definitions.ItemDef{
			Name:      plug.Name,
			TypeName:  plug.Type,
			ItemType:  bungie.ItemTypePlug,
			ClassType: bungie.ClassAny,
		}
	}

	defs.Sockets = map[uint32][]uint32{850: {90, 91, 92, 93}}

	return defs
}

// artifactInstance is the instance id of the artifact of
// [artifactProfileJSON].
const artifactInstance = "9"

// artifactProfileJSON is a profile in which the hunter c1 holds the
// artifact of [artifactDefs] as instance 9. Socket 0 holds Power from
// Pain, socket 1 Frost Renewal, socket 2 Hail The Storm, and socket 3 the
// placeholder of an empty perk socket.
//
// The character lists the plug sets of the artifact, each with the
// placeholder. Bungie reports the Tier 3 perk Brain Freeze as locked.
const artifactProfileJSON = `{
	"itemComponents": {"sockets": {"data": {"9": {"sockets": [
		{"plugHash": 1210, "isVisible": true, "isEnabled": true},
		{"plugHash": 1220, "isVisible": true, "isEnabled": true},
		{"plugHash": 1221, "isVisible": true, "isEnabled": true},
		{"plugHash": 1201, "isVisible": true, "isEnabled": true}
	]}}}},
	"characterPlugSets": {"data": {"c1": {"plugs": {
		"90": [{"plugItemHash": 1201, "canInsert": true}, {"plugItemHash": 1210, "canInsert": true},
			{"plugItemHash": 1211, "canInsert": true}, {"plugItemHash": 1212, "canInsert": true}],
		"91": [{"plugItemHash": 1201, "canInsert": true}, {"plugItemHash": 1210, "canInsert": true},
			{"plugItemHash": 1211, "canInsert": true}, {"plugItemHash": 1212, "canInsert": true},
			{"plugItemHash": 1220, "canInsert": true}, {"plugItemHash": 1221, "canInsert": true},
			{"plugItemHash": 1222, "canInsert": true}],
		"92": [{"plugItemHash": 1201, "canInsert": true}, {"plugItemHash": 1210, "canInsert": true},
			{"plugItemHash": 1211, "canInsert": true}, {"plugItemHash": 1212, "canInsert": true},
			{"plugItemHash": 1220, "canInsert": true}, {"plugItemHash": 1221, "canInsert": true},
			{"plugItemHash": 1222, "canInsert": true}, {"plugItemHash": 1230, "canInsert": true},
			{"plugItemHash": 1231, "canInsert": false}],
		"93": [{"plugItemHash": 1200, "canInsert": true}, {"plugItemHash": 1201, "canInsert": true}]
	}}}}
}`

// artifactProfile decodes [artifactProfileJSON] and then puts the plug
// with the hash sockets[i] into socket i of the artifact.
func artifactProfile(t *testing.T, sockets map[int]uint32) *bungie.Profile {
	t.Helper()

	var profile bungie.Profile

	require.NoError(t, json.Unmarshal([]byte(artifactProfileJSON), &profile))

	state := profile.ItemComponents.Sockets.Data[artifactInstance].Sockets

	for i, hash := range sockets {
		state[i].PlugHash = hash
	}

	return &profile
}

func TestPerksOfArtifact(t *testing.T) {
	t.Parallel()

	// socket returns the perk of the perk socket socket of the artifact
	// that holds active, takes the perks plugs from plug set set, and
	// offers options.
	socket := func(socket int, active Plug, set uint32, plugs []Plug, options ...Plug) Perk {
		return Perk{
			Plug:      active,
			Options:   options,
			Plugs:     plugs,
			Socket:    socket,
			PlugSet:   set,
			Exclusive: true,
		}
	}

	// tier3 returns the perk of socket 2, which takes the perks of all
	// three tiers. Bungie reports Brain Freeze as locked there.
	tier3 := func(active Plug, options ...Plug) Perk {
		perk := socket(2, active, 92, artifactTier3Plugs, options...)
		perk.Locked = artifactLockedPlugs
		perk.LockedPlugs = artifactLockedPlugs

		return perk
	}

	tests := map[string]struct {
		sockets map[int]uint32
		want    []Perk
	}{
		// Each socket offers the perks of its tiers that no socket holds.
		// The socket that resets the artifact does not hold a perk.
		"artifact offers the perks that each socket takes": {
			want: []Perk{
				socket(0, plugPowerFromPain, 90, artifactTier1Plugs, plugWindChill, plugKillingBreeze),
				socket(1, plugFrostRenewal, 91, artifactTier2Plugs,
					plugWindChill, plugKillingBreeze, plugCurativeOrbs),
				tier3(plugHailTheStorm, plugWindChill, plugKillingBreeze, plugCurativeOrbs, plugServedCold),
			},
		},
		"empty sockets offer the perks that fill them": {
			sockets: map[int]uint32{0: plugEmptyArtifact.Hash, 2: plugEmptyArtifact.Hash},
			want: []Perk{
				socket(0, plugEmptyArtifact, 90, artifactTier1Plugs, artifactTier1Plugs...),
				socket(1, plugFrostRenewal, 91, artifactTier2Plugs,
					plugPowerFromPain, plugWindChill, plugKillingBreeze, plugHailTheStorm, plugCurativeOrbs),
				tier3(plugEmptyArtifact,
					plugPowerFromPain, plugWindChill, plugKillingBreeze, plugHailTheStorm, plugCurativeOrbs,
					plugServedCold),
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			profile := artifactProfile(t, tc.sockets)
			pi := bungie.ProfileItem{InstanceID: artifactInstance, Hash: 850}
			defs := artifactDefs()

			assert.Equal(t, tc.want, perksOf(profile, defs, defs.Items[850], pi, bungietest.HunterID))
		})
	}
}

func TestSetPerkArtifact(t *testing.T) {
	t.Parallel()

	// Each case sets a perk of the artifact of [artifactProfileJSON], after
	// it puts the plug with the hash sockets[i] into socket i. wantActive
	// and wantOptions list the names of the active perk and of the options
	// of each perk socket after the call.
	active := []string{"Power from Pain", "Frost Renewal", "Hail The Storm"}
	options := [][]string{
		{"Wind Chill", "Killing Breeze"},
		{"Wind Chill", "Killing Breeze", "Curative Orbs"},
		{"Wind Chill", "Killing Breeze", "Curative Orbs", "Served Cold"},
	}

	tests := map[string]struct {
		sockets     map[int]uint32
		perk        string
		replace     string
		err         error
		wantErr     string
		want        []string
		wantActive  []string
		wantOptions [][]string
	}{
		// Every other socket then offers the replaced perk and stops
		// offering the new one.
		"tier 2 perk swap": {
			perk:       "Curative Orbs",
			replace:    "Hail The Storm",
			want:       []string{"insert 1222 into socket 2 of 9 on c1"},
			wantActive: []string{"Power from Pain", "Frost Renewal", "Curative Orbs"},
			wantOptions: [][]string{
				{"Wind Chill", "Killing Breeze"},
				{"Wind Chill", "Killing Breeze", "Hail The Storm"},
				{"Wind Chill", "Killing Breeze", "Hail The Storm", "Served Cold"},
			},
		},
		"tier 2 perk that two sockets take": {
			perk: "Curative Orbs",
			err:  ErrPerk,
			wantErr: "2 sockets of Slayer Baron Apothecary Satchel can swap to Curative Orbs, " +
				"so pass replace with the active perk of one: Frost Renewal, Hail The Storm",
			wantActive:  active,
			wantOptions: options,
		},
		"tier 2 perk in a tier 1 socket": {
			perk:    "Curative Orbs",
			replace: "Power from Pain",
			err:     ErrPerk,
			wantErr: `no socket of Slayer Baron Apothecary Satchel that holds Power from Pain can swap to ` +
				`"Curative Orbs". Sockets that can swap: Power from Pain (can swap to Wind Chill, Killing Breeze)`,
			wantActive:  active,
			wantOptions: options,
		},
		// Socket 0 holds Power from Pain, so socket 2 does not offer it.
		"perk that another socket holds": {
			perk:    "Power from Pain",
			replace: "Hail The Storm",
			err:     ErrPerk,
			wantErr: `no socket of Slayer Baron Apothecary Satchel that holds Hail The Storm can swap to ` +
				`"Power from Pain"`,
			wantActive:  active,
			wantOptions: options,
		},
		// Bungie decides whether the account has unlocked the perk, so the
		// tool sends the insert.
		"perk that Bungie reports as locked": {
			perk:       "Brain Freeze",
			replace:    "Hail The Storm",
			want:       []string{"insert 1231 into socket 2 of 9 on c1"},
			wantActive: []string{"Power from Pain", "Frost Renewal", "Brain Freeze"},
			wantOptions: [][]string{
				{"Wind Chill", "Killing Breeze"},
				{"Wind Chill", "Killing Breeze", "Hail The Storm", "Curative Orbs"},
				{"Wind Chill", "Killing Breeze", "Hail The Storm", "Curative Orbs", "Served Cold"},
			},
		},
		// The empty sockets take their perks from two plug sets. The tool
		// inserts the perk into the first of them. That socket takes only
		// Tier 1 perks, so socket 2 remains free for a perk of a higher tier.
		"tier 1 perk into the first of two empty sockets": {
			sockets:    map[int]uint32{0: plugEmptyArtifact.Hash, 2: plugEmptyArtifact.Hash},
			perk:       "Wind Chill",
			replace:    "Empty Artifact Mod",
			want:       []string{"insert 1211 into socket 0 of 9 on c1"},
			wantActive: []string{"Wind Chill", "Frost Renewal", "Empty Artifact Mod"},
			wantOptions: [][]string{
				{"Power from Pain", "Killing Breeze"},
				{"Power from Pain", "Killing Breeze", "Hail The Storm", "Curative Orbs"},
				{"Power from Pain", "Killing Breeze", "Hail The Storm", "Curative Orbs", "Served Cold"},
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			pi := bungie.ProfileItem{InstanceID: artifactInstance, Hash: 850}
			item := NewItem(artifactProfile(t, tc.sockets), artifactDefs(), pi, bungietest.HunterID, true)
			s := fixtureSnapshot(t)
			mover := &bungietest.StepMover{}

			_, _, err := s.SetPerk(t.Context(), mover, item, tc.perk, tc.replace)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				assert.Contains(t, err.Error(), tc.wantErr)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, tc.want, mover.Steps)

			var gotActive []string

			gotOptions := make([][]string, 0, len(item.Perks))

			for _, perk := range item.Perks {
				gotActive = append(gotActive, perk.Name)
				gotOptions = append(gotOptions, perk.OptionNames())
			}

			assert.Equal(t, tc.wantActive, gotActive)
			assert.Equal(t, tc.wantOptions, gotOptions)
		})
	}
}
