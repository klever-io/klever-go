package validators

import (
	"fmt"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process/headerCheck"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/kvm/mock/stub"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSemver(t *testing.T) {
	t.Parallel()

	tests := []struct {
		version    string
		expected   [3]uint64
		prerelease string
		ok         bool
	}{
		{"v1.2.3", [3]uint64{1, 2, 3}, "", true},
		{"1.2.3", [3]uint64{1, 2, 3}, "", true},
		{"V2.0.0", [3]uint64{2, 0, 0}, "", true},
		{"1.2", [3]uint64{1, 2, 0}, "", true},
		{"1", [3]uint64{1, 0, 0}, "", true},
		{"v1.2.3-rc1", [3]uint64{1, 2, 3}, "rc1", true},
		{"v1.2.3-rc.1.2", [3]uint64{1, 2, 3}, "rc.1.2", true},
		{"v1.2.3+meta", [3]uint64{1, 2, 3}, "", true},
		{" v1.2.3 ", [3]uint64{1, 2, 3}, "", true},
		{"", [3]uint64{}, "", false},
		{"abc", [3]uint64{}, "", false},
		{"1.2.3.4", [3]uint64{}, "", false},
		{"1.x.3", [3]uint64{}, "", false},
		{"*", [3]uint64{}, "", false},
	}

	for _, tc := range tests {
		parsed, prerelease, ok := parseSemver(tc.version)
		assert.Equal(t, tc.ok, ok, "version %q", tc.version)
		if tc.ok {
			assert.Equal(t, tc.expected, parsed, "version %q", tc.version)
			assert.Equal(t, tc.prerelease, prerelease, "version %q", tc.version)
		}
	}
}

func TestComparePrerelease(t *testing.T) {
	t.Parallel()

	tests := []struct {
		a, b     string
		expected int // sign only: <0, 0, >0
	}{
		{"rc1", "rc1", 0},
		{"rc1", "rc2", -1},
		{"rc2", "rc1", 1},
		{"alpha", "beta", -1},
		{"1", "2", -1},     // numeric fields compare numerically
		{"2", "10", -1},    // not lexically ("10" < "2" as strings)
		{"1", "alpha", -1}, // numeric always outranked by alphanumeric
		{"alpha", "1", 1},
		{"alpha", "alpha.1", -1}, // fewer fields, otherwise equal prefix, ranks lower
		{"alpha.1", "alpha", 1},
		{"01", "1", 0}, // numerically equal despite differing as strings
	}

	for _, tc := range tests {
		got := comparePrerelease(tc.a, tc.b)
		switch {
		case tc.expected < 0:
			assert.Negative(t, got, "comparePrerelease(%q, %q)", tc.a, tc.b)
		case tc.expected > 0:
			assert.Positive(t, got, "comparePrerelease(%q, %q)", tc.a, tc.b)
		default:
			assert.Zero(t, got, "comparePrerelease(%q, %q)", tc.a, tc.b)
		}
	}
}

func TestVersionSatisfies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		attested string
		required string
		expected bool
	}{
		{"v1.9.0", "v1.9.0", true},
		{"v1.9.1", "v1.9.0", true},
		{"v1.10.0", "v1.9.0", true},
		{"v2.0.0", "v1.9.0", true},
		{"v1.8.9", "v1.9.0", false},
		{"v1.9.0", "v2.0.0", false},
		{"", "v1.9.0", false},
		{"1.9.0", "v1.9.0", true},   // prefix-insensitive semantic match
		{"custom", "custom", true},  // exact match works for non-semver tags
		{"custom", "v1.9.0", false}, // non-parsable mismatch fails closed
		{"v1.9.0", "custom", false},
		{"v1.9.0-rc1", "v1.9.0", false}, // pre-release does not satisfy the release
		{"v1.9.1-rc1", "v1.9.0", true},  // higher numerics satisfy regardless of suffix
		{"v1.9.0", "v1.9.0-rc1", true},  // release satisfies a pre-release requirement
		// prerelease-against-prerelease at equal numeric core: identifiers are compared,
		// not just presence/absence — an older rc must not satisfy a newer one.
		{"v1.9.0-rc1", "v1.9.0-rc2", false},
		{"v1.9.0-rc2", "v1.9.0-rc1", true},
		{"v1.9.0-alpha", "v1.9.0-rc1", false},
		{"v1.9.0-rc1", "v1.9.0-alpha", true},
		{"v1.9.0-rc1", "v1.9.0-rc1", true},
	}

	for _, tc := range tests {
		assert.Equal(t, tc.expected, versionSatisfies(tc.attested, tc.required),
			"attested %q required %q", tc.attested, tc.required)
	}
}

func TestRequiredVersionForEpoch(t *testing.T) {
	t.Parallel()

	t.Run("no config means no requirement", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		v.versionsByEpochs = nil

		_, _, ok := v.requiredVersionForEpoch(10)
		assert.False(t, ok)
	})

	t.Run("wildcard means no requirement", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		v.versionsByEpochs = []config.VersionByEpochs{
			{StartEpoch: 0, Version: "*"},
		}

		_, _, ok := v.requiredVersionForEpoch(10)
		assert.False(t, ok)
	})

	t.Run("epoch ranges resolve to the latest started entry", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		// deliberately unsorted to prove order independence
		v.versionsByEpochs = []config.VersionByEpochs{
			{StartEpoch: 20, Version: "v2.0.0"},
			{StartEpoch: 0, Version: "*"},
			{StartEpoch: 10, Version: "v1.9.0"},
		}

		_, _, ok := v.requiredVersionForEpoch(5)
		assert.False(t, ok, "wildcard entry active before epoch 10")

		required, minAttested, ok := v.requiredVersionForEpoch(10)
		assert.True(t, ok)
		assert.Equal(t, "v1.9.0", required)
		assert.Equal(t, uint32(0), minAttested, "previous entry starts at 0")

		required, minAttested, ok = v.requiredVersionForEpoch(19)
		assert.True(t, ok)
		assert.Equal(t, "v1.9.0", required)
		assert.Equal(t, uint32(0), minAttested)

		required, minAttested, ok = v.requiredVersionForEpoch(25)
		assert.True(t, ok)
		assert.Equal(t, "v2.0.0", required)
		assert.Equal(t, uint32(10), minAttested, "attestations older than the v1.9.0 era do not count")
	})
}

// TestRequiredVersionForEpoch_AgreesWithHeaderIntegrityVerifier pins that
// requiredVersionForEpoch and headerCheck.headerIntegrityVerifier, fed the same
// versionsByEpochs table, select the same entry for every epoch in a representative
// range. The two lookups are consumed independently (validator demotion vs. header
// version checks) and must not silently drift apart.
func TestRequiredVersionForEpoch_AgreesWithHeaderIntegrityVerifier(t *testing.T) {
	t.Parallel()

	// deliberately unsorted and non-trivial, mirroring a real release table
	versionsByEpochs := []config.VersionByEpochs{
		{StartEpoch: 15, Version: "v2.0.0"},
		{StartEpoch: 0, Version: "*"},
		{StartEpoch: 5, Version: "v1.9.0"},
		{StartEpoch: 10, Version: "v1.9.1"},
	}

	v := setupValidatorsKApp(t)
	v.versionsByEpochs = versionsByEpochs

	// prepareVersions sorts its input in place, so pass a copy to keep the two
	// lookups fed from independently ordered tables.
	headerCopy := make([]config.VersionByEpochs, len(versionsByEpochs))
	copy(headerCopy, versionsByEpochs)
	hdrIntVer, err := headerCheck.NewHeaderIntegrityVerifier(
		[]byte("chainID"),
		headerCopy,
		"default",
		&mock.CacherStub{
			GetCalled: func(key []byte) (interface{}, bool) { return nil, false },
			PutCalled: func(key []byte, value interface{}, sizeInBytes int) bool { return false },
		},
		&mock.ForkControllerStub{},
	)
	require.NoError(t, err)

	for epoch := uint32(0); epoch <= 25; epoch++ {
		required, _, ok := v.requiredVersionForEpoch(epoch)
		headerVersion := hdrIntVer.GetVersion(epoch)

		if !ok {
			// wildcard or missing entry: headerCheck resolves it to the default
			// version rather than reporting "no requirement", so there is nothing
			// to compare for this epoch beyond both agreeing it is not a specific one.
			assert.Equal(t, "default", headerVersion, "epoch %d: wildcard should resolve to defaultVersion", epoch)
			continue
		}

		assert.Equal(t, required, headerVersion, "epoch %d: validators and headerCheck disagree on the required version", epoch)
	}
}

func TestUpdatePeerListStatus_VersionEnforcement(t *testing.T) {
	t.Parallel()

	const minSelf = int64(100)
	const minTotal = int64(500)
	const totalDelegated = int64(1000)

	enforced := versionEnforcement{active: true, demote: true, required: "v1.9.0"}

	newPeer := func(t *testing.T, list state.List) state.PeerAccountHandler {
		peerAcc, err := state.NewPeerAccount([]byte("peer"))
		require.NoError(t, err)
		peerAcc.SetList(list)
		return peerAcc
	}

	newTracker := func() *electionTracker {
		return &electionTracker{
			params:            kapp.ElectionParams{Randomness: []byte("rand"), MinNodes: 1, NodesToShuffle: 1},
			seen:              make(map[string]struct{}),
			candidates:        make(map[string]electedDemotion),
			versionCandidates: make(map[string][]byte),
		}
	}
	owner := []byte("owner")

	t.Run("outdated eligible validator becomes a budgeted demotion candidate", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.8.0", BlsPubKey: []byte("peer")}
		peerAcc := newPeer(t, state.List_eligible)
		tracker := newTracker()

		v.updatePeerListStatusForElection(tracker, owner, val, peerAcc, minSelf, minTotal, totalDelegated, enforced)
		assert.Equal(t, state.List_eligible, peerAcc.GetList(), "demotion is applied after the loop, under the seat budget")
		assert.Equal(t, owner, tracker.versionCandidates["peer"])
		assert.False(t, val.VersionDemoted)
	})

	t.Run("validator without attestation becomes a demotion candidate", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, BlsPubKey: []byte("peer")}
		peerAcc := newPeer(t, state.List_eligible)
		tracker := newTracker()

		v.updatePeerListStatusForElection(tracker, owner, val, peerAcc, minSelf, minTotal, totalDelegated, enforced)
		assert.Contains(t, tracker.versionCandidates, "peer")
	})

	t.Run("elected outdated validator joins the tracker's seat budget", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.8.0", BlsPubKey: []byte("peer")}
		peerAcc := newPeer(t, state.List_elected)
		tracker := newTracker()

		v.updatePeerListStatusForElection(tracker, owner, val, peerAcc, minSelf, minTotal, totalDelegated, enforced)
		assert.Equal(t, state.List_elected, peerAcc.GetList())
		assert.Equal(t, electedDemotion{ownerAddress: owner, list: state.List_observer, versionDemoted: true}, tracker.candidates["peer"])
		assert.NotContains(t, tracker.versionCandidates, "peer")
	})

	t.Run("stake shortfall does not shield an elected outdated validator", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.8.0", BlsPubKey: []byte("peer")}
		peerAcc := newPeer(t, state.List_elected)
		tracker := newTracker()

		v.updatePeerListStatusForElection(tracker, owner, val, peerAcc, minSelf, minTotal, minTotal-1, enforced)
		assert.Equal(t, electedDemotion{ownerAddress: owner, list: state.List_waiting, versionDemoted: true}, tracker.candidates["peer"],
			"leaves through the stake list but stays marked, so recovered stake alone does not bring it back")
	})

	t.Run("without guards an elected outdated validator is only a stake candidate", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.8.0", BlsPubKey: []byte("peer")}
		peerAcc := newPeer(t, state.List_elected)
		tracker := newTracker()

		guardFailed := versionEnforcement{active: true, required: "v1.9.0"}
		v.updatePeerListStatusForElection(tracker, owner, val, peerAcc, minSelf, minTotal, totalDelegated, guardFailed)
		assert.NotContains(t, tracker.candidates, "peer")
		assert.Equal(t, state.List_elected, peerAcc.GetList())
	})

	t.Run("attested validator stays eligible", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.9.0"}
		peerAcc := newPeer(t, state.List_eligible)

		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, enforced)
		assert.Equal(t, state.List_eligible, peerAcc.GetList())
	})

	t.Run("newer attested version stays eligible", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v2.0.0"}
		peerAcc := newPeer(t, state.List_eligible)

		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, enforced)
		assert.Equal(t, state.List_eligible, peerAcc.GetList())
	})

	t.Run("demoted validator is restored after attesting", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.9.0"}
		peerAcc := newPeer(t, state.List_observer)

		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, enforced)
		assert.Equal(t, state.List_eligible, peerAcc.GetList())
	})

	t.Run("no enforcement keeps unattested validator eligible", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf}
		peerAcc := newPeer(t, state.List_eligible)

		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, versionEnforcement{})
		assert.Equal(t, state.List_eligible, peerAcc.GetList())
	})

	t.Run("guard lapse does not demote new validators", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.8.0"}
		peerAcc := newPeer(t, state.List_eligible)

		guardFailed := versionEnforcement{active: true, required: "v1.9.0"}
		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, guardFailed)
		assert.Equal(t, state.List_eligible, peerAcc.GetList())
	})

	t.Run("guard lapse keeps unattested observers demoted", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.8.0"}
		peerAcc := newPeer(t, state.List_observer)

		guardFailed := versionEnforcement{active: true, required: "v1.9.0"}
		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, guardFailed)
		assert.Equal(t, state.List_observer, peerAcc.GetList(), "no unattested restore on guard lapse")
	})

	t.Run("guard lapse restores attested observers", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.9.0"}
		peerAcc := newPeer(t, state.List_observer)

		guardFailed := versionEnforcement{active: true, required: "v1.9.0"}
		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, guardFailed)
		assert.Equal(t, state.List_eligible, peerAcc.GetList())
	})

	t.Run("guard lapse keeps version-demoted stake-shortfall returners out", func(t *testing.T) {
		for _, from := range []state.List{state.List_inactive, state.List_waiting} {
			v := setupValidatorsKApp(t)
			val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.8.0", VersionDemoted: true}
			peerAcc := newPeer(t, from)

			guardFailed := versionEnforcement{active: true, required: "v1.9.0"}
			v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, guardFailed)
			assert.Equal(t, state.List_observer, peerAcc.GetList(), "from %s: a version demotion holds until a satisfying attestation", from)
		}
	})

	t.Run("guard lapse lets never-demoted returners back, e.g. after unjail", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.8.0"}
		peerAcc := newPeer(t, state.List_waiting)

		guardFailed := versionEnforcement{active: true, required: "v1.9.0"}
		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, guardFailed)
		assert.Equal(t, state.List_eligible, peerAcc.GetList(), "only a version demotion keeps a validator out while the guards lapse")
	})

	t.Run("satisfying attestation clears the version demotion", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.9.0", VersionDemoted: true}
		peerAcc := newPeer(t, state.List_observer)

		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, enforced)
		assert.Equal(t, state.List_eligible, peerAcc.GetList())
		assert.False(t, val.VersionDemoted)
	})

	t.Run("guard lapse lets attested stake-shortfall returners in", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.9.0"}
		peerAcc := newPeer(t, state.List_inactive)

		guardFailed := versionEnforcement{active: true, required: "v1.9.0"}
		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, guardFailed)
		assert.Equal(t, state.List_eligible, peerAcc.GetList())
	})

	t.Run("stake shortfall does not launder a version demotion", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		// epoch 1: demoted for its version (as applyDemotions/demoteEligibleForVersion do)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.8.0", VersionDemoted: true}
		peerAcc := newPeer(t, state.List_observer)

		// epoch 2: self stake drops below the minimum, the stake check takes over
		val.SelfStake = minSelf - 1
		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, enforced)
		require.Equal(t, state.List_inactive, peerAcc.GetList())
		require.True(t, val.VersionDemoted, "the stake path keeps the mark")

		// epoch 3: stake recovers while the guards have lapsed, attestation still stale
		val.SelfStake = minSelf
		guardFailed := versionEnforcement{active: true, required: "v1.9.0"}
		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, guardFailed)
		assert.Equal(t, state.List_observer, peerAcc.GetList(), "the demotion must survive the stake round trip")
	})

	t.Run("disabled requirement restores observers", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf}
		peerAcc := newPeer(t, state.List_observer)

		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, versionEnforcement{})
		assert.Equal(t, state.List_eligible, peerAcc.GetList(), "mechanism off means nobody is held back")
	})

	t.Run("version-demoted validator back on an electable list leaves only through the budget", func(t *testing.T) {
		guardFailed := versionEnforcement{active: true, required: "v1.9.0"}
		for _, list := range []state.List{state.List_eligible, state.List_elected} {
			v := setupValidatorsKApp(t)
			// e.g. jailed while marked, then promoted from jail because seats ran short
			val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v1.8.0", VersionDemoted: true, BlsPubKey: []byte("peer")}
			peerAcc := newPeer(t, list)
			tracker := newTracker()

			v.updatePeerListStatusForElection(tracker, owner, val, peerAcc, minSelf, minTotal, totalDelegated, guardFailed)
			assert.Equal(t, list, peerAcc.GetList(), "%s: not removed outside the seat budget", list)
			if list == state.List_elected {
				assert.Equal(t, electedDemotion{ownerAddress: owner, list: state.List_observer, versionDemoted: true}, tracker.candidates["peer"])
			} else {
				assert.Contains(t, tracker.versionCandidates, "peer")
			}
		}
	})

	t.Run("stale attestation is a demotion candidate", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, AttestedVersion: "v99.9.9", AttestedEpoch: 5, BlsPubKey: []byte("peer")}
		peerAcc := newPeer(t, state.List_eligible)
		tracker := newTracker()

		fresh := versionEnforcement{active: true, demote: true, required: "v1.9.0", minAttestedEpoch: 10}
		v.updatePeerListStatusForElection(tracker, owner, val, peerAcc, minSelf, minTotal, totalDelegated, fresh)
		assert.Contains(t, tracker.versionCandidates, "peer", "old inflated attestation must not count")
	})

	t.Run("stake checks take precedence over version", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf - 1, AttestedVersion: "v1.8.0"}
		peerAcc := newPeer(t, state.List_eligible)

		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, enforced)
		assert.Equal(t, state.List_inactive, peerAcc.GetList())
	})

	t.Run("jailed validator list is not touched", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		val := &ValidatorData{SelfStake: minSelf, Jailed: true}
		peerAcc := newPeer(t, state.List_jailed)

		v.updatePeerListStatus(val, peerAcc, minSelf, minTotal, totalDelegated, enforced)
		assert.Equal(t, state.List_jailed, peerAcc.GetList())
	})
}

// attestationTestSetup builds a validators KApp with in-memory kapp storage holding
// one ValidatorData entry per owner, plus matching validator infos.
// attestationTestSetup builds a validatorsKApp plus a validatorInfos snapshot for
// computeVersionEnforcement. By default each validator's live peer account list is kept
// in sync with its validatorInfos.List entry (matching production, where the snapshot is
// normally still current) — pass a same-shaped map in peerListByOwner to diverge them,
// simulating a validator whose peer account was reclassified (e.g. jailed) after the
// snapshot was taken but before this runs in the same epoch boundary.
func attestationTestSetup(
	t *testing.T,
	attestedByOwner map[string]string,
	listByOwner map[string]string,
	peerListByOwner ...map[string]string,
) (*validatorsKApp, []*state.ValidatorInfo, state.KAppAccountHandler) {
	v := setupValidatorsKApp(t)
	addFunctionalCacher(t, v)

	var peerOverrides map[string]string
	if len(peerListByOwner) > 0 {
		peerOverrides = peerListByOwner[0]
	}

	rawData := make(map[string][]byte)
	loadKApp := func(address []byte) (state.KAppAccountHandler, error) {
		return &mock.KAppAccountHandlerStub{
			GetStorageCalled: func(key []byte) []byte {
				return rawData[string(key)]
			},
			SetStorageCalled: func(key []byte, value []byte) error {
				rawData[string(key)] = value
				return nil
			},
		}, nil
	}
	v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = loadKApp
	v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppUncachedCalled = loadKApp

	app, err := v.getKApp()
	require.NoError(t, err)

	validatorInfos := make([]*state.ValidatorInfo, 0, len(attestedByOwner))
	for owner, attested := range attestedByOwner {
		blsKey := []byte("bls_" + owner)
		val := &ValidatorData{
			BlsPubKey:       blsKey,
			SelfStake:       1000,
			AttestedVersion: attested,
		}
		require.NoError(t, v.setValidator(app, []byte(owner), val))

		list := state.List_eligible.String()
		if fromMap, ok := listByOwner[owner]; ok {
			list = fromMap
		}

		validatorInfos = append(validatorInfos, &state.ValidatorInfo{
			OwnerAddress: []byte(owner),
			PublicKey:    blsKey,
			List:         list,
		})

		peerList := list
		if fromMap, ok := peerOverrides[owner]; ok {
			peerList = fromMap
		}
		peerAcc, err := v.loadPeerAccount(blsKey)
		require.NoError(t, err)
		peerAcc.SetList(state.List(state.List_value[peerList])) // #nosec G115
	}

	return v, validatorInfos, app
}

func TestComputeVersionEnforcement(t *testing.T) {
	t.Parallel()

	requiredVersions := []config.VersionByEpochs{
		{StartEpoch: 0, Version: "*"},
		{StartEpoch: 10, Version: "v1.9.0"},
	}

	t.Run("fork flag disabled means no enforcement", func(t *testing.T) {
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.9.0",
			"owner3": "v1.9.0",
		}, nil)
		v.versionsByEpochs = requiredVersions
		v.forkController.(*mock.ForkControllerStub).VersionAttestationValue = false

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.False(t, enforcement.demote)
	})

	t.Run("wildcard epoch means no enforcement", func(t *testing.T) {
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.9.0",
			"owner3": "v1.9.0",
		}, nil)
		v.versionsByEpochs = requiredVersions

		enforcement := v.computeVersionEnforcement(app, infos, 5)
		assert.False(t, enforcement.demote)
	})

	t.Run("exact two thirds attested enables enforcement", func(t *testing.T) {
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v2.0.0",
			"owner3": "",
		}, nil)
		v.versionsByEpochs = requiredVersions

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.True(t, enforcement.demote)
		assert.Equal(t, "v1.9.0", enforcement.required)
	})

	t.Run("below two thirds attested disables enforcement", func(t *testing.T) {
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.8.0",
			"owner3": "",
		}, nil)
		v.versionsByEpochs = requiredVersions

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.False(t, enforcement.demote)
	})

	t.Run("only electable lists count towards the threshold", func(t *testing.T) {
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.9.0",
			"owner3": "", // jailed: excluded from the electable set
			"owner4": "", // inactive: excluded from the electable set
			"owner5": "", // waiting: not electable, must not dilute or inflate the ratio
		}, map[string]string{
			"owner3": state.List_jailed.String(),
			"owner4": state.List_inactive.String(),
			"owner5": state.List_waiting.String(),
		})
		v.versionsByEpochs = requiredVersions

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.True(t, enforcement.demote)
	})

	t.Run("waiting attesters cannot flip enforcement on", func(t *testing.T) {
		// 2 electable (1 attested = 50%) + 4 attested waiting validators;
		// counting waiting would fake a 5/6 supermajority
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "",
			"owner3": "v1.9.0",
			"owner4": "v1.9.0",
			"owner5": "v1.9.0",
			"owner6": "v1.9.0",
		}, map[string]string{
			"owner3": state.List_waiting.String(),
			"owner4": state.List_waiting.String(),
			"owner5": state.List_waiting.String(),
			"owner6": state.List_waiting.String(),
		})
		v.versionsByEpochs = requiredVersions

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.False(t, enforcement.demote, "waiting validators must not count towards the supermajority")
		assert.True(t, enforcement.active)
	})

	t.Run("floor guard blocks demotion below shuffler minimum", func(t *testing.T) {
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.9.0",
			"owner3": "",
		}, nil)
		v.versionsByEpochs = requiredVersions
		v.minElectableNodes = 3 // demoting owner3 would leave only 2 electable

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.False(t, enforcement.demote, "attested set below shuffler minimum must not demote")
		assert.True(t, enforcement.active)

		v.minElectableNodes = 2
		enforcement = v.computeVersionEnforcement(app, infos, 10)
		assert.True(t, enforcement.demote)
	})

	t.Run("stale attestations do not count towards the supermajority", func(t *testing.T) {
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v2.0.0",
			"owner2": "v2.0.0",
			"owner3": "",
		}, nil)
		// entries: 10 -> v1.9.0, 20 -> v2.0.0; attesting for epoch 20 requires AttestedEpoch >= 10
		v.versionsByEpochs = []config.VersionByEpochs{
			{StartEpoch: 0, Version: "*"},
			{StartEpoch: 10, Version: "v1.9.0"},
			{StartEpoch: 20, Version: "v2.0.0"},
		}
		// all attestations were stored with AttestedEpoch 0 in attestationTestSetup
		enforcement := v.computeVersionEnforcement(app, infos, 20)
		assert.False(t, enforcement.demote, "attestations from before the previous era are stale")
		assert.True(t, enforcement.active)
		assert.Equal(t, uint32(10), enforcement.minAttestedEpoch)
	})

	t.Run("no active validators disables enforcement", func(t *testing.T) {
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0",
		}, map[string]string{
			"owner1": state.List_inactive.String(),
		})
		v.versionsByEpochs = requiredVersions

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.False(t, enforcement.demote)
	})

	t.Run("demotion refused when it would empty the elected list", func(t *testing.T) {
		// 1 elected (unsatisfied) + 3 eligible (satisfied): supermajority (3*3=9 >= 4*2=8)
		// and the floor (disabled, minElectableNodes=0) both hold, but demoting the one
		// elected validator would leave the elected list empty — sharding's
		// computeNodesConfigFromList aborts epoch preparation entirely on that, so this
		// guard must block demotion regardless of the other two passing.
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "",       // elected, unsatisfied
			"owner2": "v1.9.0", // eligible, satisfied
			"owner3": "v1.9.0", // eligible, satisfied
			"owner4": "v1.9.0", // eligible, satisfied
		}, map[string]string{
			"owner1": state.List_elected.String(),
		})
		v.versionsByEpochs = requiredVersions

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.False(t, enforcement.demote, "must not demote the only elected validator and empty the elected list")
		assert.True(t, enforcement.active)
	})

	t.Run("demotion proceeds when at least one elected validator satisfies", func(t *testing.T) {
		// Same shape as above, but owner1 (elected) is satisfied too, so demoting the
		// unsatisfied eligible validators cannot empty the elected list.
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0", // elected, satisfied
			"owner2": "v1.9.0", // eligible, satisfied
			"owner3": "v1.9.0", // eligible, satisfied
			"owner4": "",       // eligible, unsatisfied
		}, map[string]string{
			"owner1": state.List_elected.String(),
		})
		v.versionsByEpochs = requiredVersions

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.True(t, enforcement.demote)
	})

	t.Run("stale snapshot: a since-jailed validator does not inflate the guards", func(t *testing.T) {
		// owner2's validatorInfos snapshot still says "eligible" (as it would have been
		// when the epoch-start snapshot was taken), but its live peer account is already
		// "jailed" — simulating the ratings pass jailing it earlier in the same epoch
		// boundary, before this runs. The stale entry must not count towards either guard:
		// with it wrongly included, satisfied=2 meets a floor of 2; excluded, satisfied=1
		// does not.
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0", // eligible, satisfied, not stale
			"owner2": "v1.9.0", // snapshot says eligible+satisfied, but peer account is jailed
			"owner3": "",       // eligible, unsatisfied
		}, nil, map[string]string{
			"owner2": state.List_jailed.String(),
		})
		v.versionsByEpochs = requiredVersions
		v.minElectableNodes = 2

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.False(t, enforcement.demote, "a since-jailed validator must not count towards the floor guard")
		assert.True(t, enforcement.active)
	})

	t.Run("unreadable validator record counts as electable but unsatisfied", func(t *testing.T) {
		// 4 electable validators: 2 satisfied, 1 genuinely unsatisfied, 1 unreadable.
		// True support is 2/4 = 50%, below the 2/3 supermajority. If an unreadable
		// record were excluded from the denominator instead of counted as unsatisfied,
		// this would wrongly read as 2/3 = 66.7% and pass the guard — this fixture is
		// built specifically so the two behaviors diverge (a 3-validator fixture where
		// the unreadable one is the only difference between pass/fail doesn't, since
		// excluding vs. counting-as-unsatisfied both fail the guard the same way there).
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.9.0",
			"owner3": "",
			"owner4": "v1.9.0",
		}, nil)
		v.versionsByEpochs = requiredVersions

		// Corrupt owner4's stored record so getValidator fails to unmarshal it
		// (the test marshalizer is JSON-backed; this is simply not valid JSON).
		require.NoError(t, app.SetStorage(v.validatorKey([]byte("owner4")), []byte("not valid record data")))

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.False(t, enforcement.demote, "an unreadable record must count towards the electable denominator, not disappear from it")
		assert.True(t, enforcement.active)
	})

	t.Run("unreadable sole elected validator's record still counts towards the elected-list guard", func(t *testing.T) {
		// owner1 is the only elected validator and its record is unreadable. If the
		// guard only counted successfully-loaded records towards tally.elected, this
		// would read as "no elected validators" (tally.elected == 0) and vacuously pass
		// preservesElectedList, wrongly allowing demotion to empty the elected list.
		v, infos, app := attestationTestSetup(t, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.9.0",
			"owner3": "v1.9.0",
		}, map[string]string{
			"owner1": state.List_elected.String(),
		})
		v.versionsByEpochs = requiredVersions

		require.NoError(t, app.SetStorage(v.validatorKey([]byte("owner1")), []byte("not valid record data")))

		enforcement := v.computeVersionEnforcement(app, infos, 10)
		assert.False(t, enforcement.demote, "an unreadable elected validator's record must not let the elected-list guard pass vacuously")
		assert.True(t, enforcement.active)
	})
}

func TestUpdateValidator_VersionAttestation(t *testing.T) {
	t.Parallel()

	ownerAddress := makeAddress("owner")

	setup := func(t *testing.T, forkActive bool) (*validatorsKApp, []byte) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)
		addStorageCacher(v)
		blsKey := registerValidator(t, v, ownerAddress)
		v.forkController.(*mock.ForkControllerStub).VersionAttestationValue = forkActive
		return v, blsKey
	}

	t.Run("attestation is stored when fork is active", func(t *testing.T) {
		v, blsKey := setup(t, true)

		// registerValidator's own addContext call leaves the block header's Epoch at its
		// zero value, which would make a broken AttestedEpoch recording (e.g. storing 0,
		// or reading the wrong header field) indistinguishable from a correct one. Override
		// with a nonzero epoch so the assertion below actually pins the recording, not just
		// the comparison logic that consumes it.
		const expectedEpoch = uint32(42)
		ctx := kapp.NewKappContext(kapp.ArgsNewKAppContext{
			ContractID:     0,
			Block:          &block.Block{Header: &block.BlockHeader{Nonce: 1, Epoch: expectedEpoch}},
			TxHash:         make([]byte, 32),
			IsScSimulation: true,
		})
		v.KAppController = &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}

		tc := &transaction.ValidatorConfigContract{
			Config: &transaction.ValidatorConfig{
				BLSPublicKey: blsKey,
				NodeVersion:  "v1.9.0",
			},
		}

		resultCode, err := v.UpdateValidator(ownerAddress, tc)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, resultCode)

		app, err := v.getKApp()
		require.NoError(t, err)
		val, err := v.getValidator(app, ownerAddress)
		require.NoError(t, err)
		assert.Equal(t, "v1.9.0", val.AttestedVersion)
		assert.Equal(t, expectedEpoch, val.AttestedEpoch)
	})

	t.Run("attestation is ignored before the fork", func(t *testing.T) {
		v, blsKey := setup(t, false)

		tc := &transaction.ValidatorConfigContract{
			Config: &transaction.ValidatorConfig{
				BLSPublicKey: blsKey,
				NodeVersion:  "v1.9.0",
			},
		}

		resultCode, err := v.UpdateValidator(ownerAddress, tc)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, resultCode)

		app, err := v.getKApp()
		require.NoError(t, err)
		val, err := v.getValidator(app, ownerAddress)
		require.NoError(t, err)
		assert.Equal(t, "", val.AttestedVersion)
	})

	t.Run("oversized version is rejected", func(t *testing.T) {
		v, blsKey := setup(t, true)

		tc := &transaction.ValidatorConfigContract{
			Config: &transaction.ValidatorConfig{
				BLSPublicKey: blsKey,
				NodeVersion:  "v1.9.0-longbuildsuffix",
			},
		}

		resultCode, _ := v.UpdateValidator(ownerAddress, tc)
		assert.Equal(t, transaction.Transaction_ParameterInvalid, resultCode)
	})

	t.Run("invalid utf8 version is rejected", func(t *testing.T) {
		v, blsKey := setup(t, true)

		tc := &transaction.ValidatorConfigContract{
			Config: &transaction.ValidatorConfig{
				BLSPublicKey: blsKey,
				NodeVersion:  string([]byte{0xff, 0xfe}),
			},
		}

		resultCode, _ := v.UpdateValidator(ownerAddress, tc)
		assert.Equal(t, transaction.Transaction_ParameterInvalid, resultCode)
	})
}

func TestProcessEconomicsEndOfEpoch_VersionDemotionAndRestore(t *testing.T) {
	t.Parallel()

	const currentEpoch = uint32(10)
	// version demotions only run under the fixAuditChangesV7 election tracker
	election := kapp.ElectionParams{Randomness: []byte("rand"), MinNodes: 2, NodesToShuffle: 2}

	setupEconomics := func(t *testing.T) *validatorsKApp {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)
		v.forkController.(*mock.ForkControllerStub).FixAuditChangesV7Value = true

		mockProposalController := &mock.ProposalControllerStub{
			GetParameterIntCalled: func(param kapps.EnumParameter) int64 {
				switch param {
				case kapps.EnumParameter_MinSelfDelegatedAmount:
					return 100000
				case kapps.EnumParameter_MinTotalDelegatedAmount:
					return 100000
				default:
					return 0
				}
			},
		}
		v.KAppController = &stub.KAppControllerStub{
			GetProposalControllerCalled: func() kapps.ActiveProposalController {
				return mockProposalController
			},
		}

		v.versionsByEpochs = []config.VersionByEpochs{
			{StartEpoch: 0, Version: "*"},
			{StartEpoch: 10, Version: "v1.9.0"},
		}

		return v
	}

	buildStorage := func(t *testing.T, v *validatorsKApp, attested map[string]string) []*state.ValidatorInfo {
		t.Helper()

		rawData := make(map[string][]byte)
		loadKApp := func(address []byte) (state.KAppAccountHandler, error) {
			return &mock.KAppAccountHandlerStub{
				GetStorageCalled: func(key []byte) []byte {
					return rawData[string(key)]
				},
				SetStorageCalled: func(key []byte, value []byte) error {
					rawData[string(key)] = value
					return nil
				},
			}, nil
		}
		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = loadKApp
		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppUncachedCalled = loadKApp

		app, err := v.getKApp()
		require.NoError(t, err)

		infos := make([]*state.ValidatorInfo, 0, len(attested))
		for owner, version := range attested {
			blsKey := []byte("bls_" + owner)
			val := &ValidatorData{
				BlsPubKey:       blsKey,
				RewardsAddress:  []byte(owner),
				SelfStake:       200000,
				AttestedVersion: version,
			}
			require.NoError(t, v.setValidator(app, []byte(owner), val))

			pd := &PeerData{
				Buckets: map[string]*PeerBucket{
					fmt.Sprintf("bucket_%s", owner): {
						DelegatedEpoch:   5,
						UndelegatedEpoch: 4294967295,
						Value:            200000,
						Address:          []byte(owner),
					},
				},
			}
			require.NoError(t, v.setValidatorBuckets(app, []byte(owner), pd))

			peerAcc, err := v.accountsCacher.LoadPeer(blsKey)
			require.NoError(t, err)
			peerAcc.SetList(state.List_eligible)

			infos = append(infos, &state.ValidatorInfo{
				OwnerAddress: []byte(owner),
				PublicKey:    blsKey,
				List:         state.List_eligible.String(),
			})
		}

		return infos
	}

	t.Run("outdated validator is demoted and restored after attesting", func(t *testing.T) {
		v := setupEconomics(t)
		infos := buildStorage(t, v, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.9.0",
			"owner3": "v1.8.0",
		})

		require.NoError(t, v.ProcessEconomicsEndOfEpoch(currentEpoch, infos, election))

		outdatedPeer, err := v.accountsCacher.GetExistingPeer([]byte("bls_owner3"))
		require.NoError(t, err)
		assert.Equal(t, state.List_observer, outdatedPeer.GetList(), "outdated validator should be observer")

		updatedPeer, err := v.accountsCacher.GetExistingPeer([]byte("bls_owner1"))
		require.NoError(t, err)
		assert.Equal(t, state.List_eligible, updatedPeer.GetList(), "attested validator should stay eligible")

		// validator attests the required version (as the ValidatorConfig tx would do)
		app, err := v.getKApp()
		require.NoError(t, err)
		val, err := v.getValidator(app, []byte("owner3"))
		require.NoError(t, err)
		val.AttestedVersion = "v1.9.0"
		val.AttestedEpoch = currentEpoch
		require.NoError(t, v.setValidator(app, []byte("owner3"), val))
		require.NoError(t, v.saveKApp(app))

		// observer stays in validator infos, so the next end-of-epoch restores it
		// (buildStorage fills infos from a map, so locate owner3 by address)
		for _, info := range infos {
			if string(info.OwnerAddress) == "owner3" {
				info.List = state.List_observer.String()
			}
		}
		require.NoError(t, v.ProcessEconomicsEndOfEpoch(currentEpoch+1, infos, election))

		restoredPeer, err := v.accountsCacher.GetExistingPeer([]byte("bls_owner3"))
		require.NoError(t, err)
		assert.Equal(t, state.List_eligible, restoredPeer.GetList(), "attested validator should be restored")
	})

	t.Run("no demotion without attested supermajority", func(t *testing.T) {
		v := setupEconomics(t)
		infos := buildStorage(t, v, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.8.0",
			"owner3": "",
		})

		require.NoError(t, v.ProcessEconomicsEndOfEpoch(currentEpoch, infos, election))

		for _, blsKey := range []string{"bls_owner1", "bls_owner2", "bls_owner3"} {
			peerAcc, err := v.accountsCacher.GetExistingPeer([]byte(blsKey))
			require.NoError(t, err)
			assert.Equal(t, state.List_eligible, peerAcc.GetList(),
				"validator %s should stay eligible without supermajority", blsKey)
		}
	})

	t.Run("no demotion before the required epoch", func(t *testing.T) {
		v := setupEconomics(t)
		infos := buildStorage(t, v, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.9.0",
			"owner3": "",
		})

		require.NoError(t, v.ProcessEconomicsEndOfEpoch(9, infos, election))

		outdatedPeer, err := v.accountsCacher.GetExistingPeer([]byte("bls_owner3"))
		require.NoError(t, err)
		assert.Equal(t, state.List_eligible, outdatedPeer.GetList())
	})

	t.Run("no demotion without the election tracker", func(t *testing.T) {
		v := setupEconomics(t)
		v.forkController.(*mock.ForkControllerStub).FixAuditChangesV7Value = false
		infos := buildStorage(t, v, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.9.0",
			"owner3": "v1.8.0",
		})

		require.NoError(t, v.ProcessEconomicsEndOfEpoch(currentEpoch, infos, election))

		outdatedPeer, err := v.accountsCacher.GetExistingPeer([]byte("bls_owner3"))
		require.NoError(t, err)
		assert.Equal(t, state.List_eligible, outdatedPeer.GetList(), "without a seat budget nothing is demoted")
	})

	t.Run("eligible demotions stop at the node minimum", func(t *testing.T) {
		v := setupEconomics(t)
		infos := buildStorage(t, v, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.9.0",
			"owner3": "v1.9.0",
			"owner4": "v1.9.0",
			"owner5": "v1.8.0",
			"owner6": "v1.8.0",
		})

		fiveNodes := election
		fiveNodes.MinNodes = 5
		require.NoError(t, v.ProcessEconomicsEndOfEpoch(currentEpoch, infos, fiveNodes))

		app, err := v.getKApp()
		require.NoError(t, err)
		electable, demoted := 0, 0
		for _, owner := range []string{"owner1", "owner2", "owner3", "owner4", "owner5", "owner6"} {
			peerAcc, errPeer := v.accountsCacher.GetExistingPeer([]byte("bls_" + owner))
			require.NoError(t, errPeer)
			val, errVal := v.getValidator(app, []byte(owner))
			require.NoError(t, errVal)
			switch peerAcc.GetList() {
			case state.List_eligible, state.List_elected:
				electable++
			case state.List_observer:
				demoted++
				assert.True(t, val.VersionDemoted, "%s demoted for its version must be marked", owner)
			}
		}
		assert.Equal(t, 5, electable, "one of the two outdated validators keeps its list to hold MinNodes")
		assert.Equal(t, 1, demoted)
	})

	t.Run("a rotated key does not count its owner twice in the guards", func(t *testing.T) {
		v := setupEconomics(t)
		infos := buildStorage(t, v, map[string]string{
			"owner1": "v1.9.0",
			"owner2": "v1.8.0",
			"owner3": "",
		})
		// owner1 rotated its key twice: the revoked keys stay in the infos on their old list
		for i := 0; i < 2; i++ {
			infos = append(infos, &state.ValidatorInfo{
				OwnerAddress:    []byte("owner1"),
				PublicKey:       []byte(fmt.Sprintf("bls_owner1_old%d", i)),
				List:            state.List_eligible.String(),
				IsPubKeyRevoked: true,
			})
		}
		app, err := v.getKApp()
		require.NoError(t, err)

		tally := v.tallyElectableVersions(app, infos, versionEnforcement{active: true, required: "v1.9.0"})
		assert.Equal(t, 3, tally.electable)
		assert.Equal(t, 1, tally.satisfied, "1 of 3 attested: no supermajority, however often owner1 rotated")
	})
}

func TestRegister_VersionAttestation(t *testing.T) {
	t.Parallel()

	ownerAddress := makeAddress("owner")
	const registerEpoch = uint32(42)

	setup := func(t *testing.T, forkActive bool) *validatorsKApp {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)
		addStorageCacher(v)
		v.forkController.(*mock.ForkControllerStub).VersionAttestationValue = forkActive

		// nonzero epoch so the assertions pin AttestedEpoch to the block header
		ctx := kapp.NewKappContext(kapp.ArgsNewKAppContext{
			ContractID:     0,
			Block:          &block.Block{Header: &block.BlockHeader{Nonce: 1, Epoch: registerEpoch}},
			TxHash:         make([]byte, 32),
			IsScSimulation: true,
		})
		v.KAppController = &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		return v
	}

	register := func(t *testing.T, v *validatorsKApp, nodeVersion string) ([]byte, transaction.Transaction_TXResultCode, error) {
		key := newTestBLSKey(t)
		tc := &transaction.CreateValidatorContract{
			OwnerAddress: ownerAddress,
			Config: &transaction.ValidatorConfig{
				RewardAddress: ownerAddress,
				Commission:    1000,
				BLSPublicKey:  key.pub,
				BLSSignature:  key.proof(t, ownerAddress),
				CanDelegate:   true,
				NodeVersion:   nodeVersion,
			},
		}
		resultCode, err := v.Register(ownerAddress, tc)
		return key.pub, resultCode, err
	}

	t.Run("attestation is stored when fork is active", func(t *testing.T) {
		v := setup(t, true)

		_, resultCode, err := register(t, v, "v1.9.0")
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, resultCode)

		app, err := v.getKApp()
		require.NoError(t, err)
		val, err := v.getValidator(app, ownerAddress)
		require.NoError(t, err)
		assert.Equal(t, "v1.9.0", val.AttestedVersion)
		assert.Equal(t, registerEpoch, val.AttestedEpoch)
	})

	t.Run("attestation is ignored before the fork", func(t *testing.T) {
		v := setup(t, false)

		_, resultCode, err := register(t, v, "v1.9.0")
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, resultCode)

		app, err := v.getKApp()
		require.NoError(t, err)
		val, err := v.getValidator(app, ownerAddress)
		require.NoError(t, err)
		assert.Equal(t, "", val.AttestedVersion)
		assert.Equal(t, uint32(0), val.AttestedEpoch)
	})

	t.Run("invalid version is rejected before the BLS key is claimed", func(t *testing.T) {
		v := setup(t, true)

		blsKey, resultCode, err := register(t, v, string([]byte{0xff, 0xfe}))
		require.Error(t, err)
		assert.Equal(t, transaction.Transaction_ParameterInvalid, resultCode)

		peerAcc, err := v.loadPeerAccount(blsKey)
		require.NoError(t, err)
		assert.Empty(t, peerAcc.GetOwnerAddress(), "a refused registration must not bind the BLS key")

		app, err := v.getKApp()
		require.NoError(t, err)
		_, err = v.getValidator(app, ownerAddress)
		assert.Error(t, err, "a refused registration must not store the validator")
	})
}
