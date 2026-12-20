package validators

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data/state"
)

// versionWildcard is the versions.versionsByEpochs entry meaning "no specific version required"
const versionWildcard = "*"

// Outdated validators are only demoted when at least 2/3 of the electable set
// (elected + eligible) already attested a satisfying version, so enforcement can
// never demote more than 1/3 of the validators that carry consensus.
const (
	versionEnforcementNumerator   = 2
	versionEnforcementDenominator = 3
)

// versionEnforcement is the per-epoch decision on demoting validators without a
// satisfying attested node version.
type versionEnforcement struct {
	// active reports that a specific node version is required for the target epoch
	// (versionAttestation fork enabled and a non-wildcard versionsByEpochs entry)
	active bool
	// demote reports that the safety guards passed and unsatisfied validators become
	// candidates for demotion to the observer list this epoch, within the election
	// tracker's seat budget. When active is set but demote is not, no new demotions
	// happen, and validators already demoted (VersionDemoted) stay on the observer list
	// until they attest a satisfying version (prevents restore/demote oscillation); one
	// that got back onto an electable list is a budgeted candidate again instead.
	demote bool
	// required is the version demanded for the target epoch
	required string
	// minAttestedEpoch is the minimum AttestedEpoch for an attestation to count. It is
	// the start epoch of the versionsByEpochs entry preceding the required one, so an
	// attestation made anywhere in that previous release cycle still counts for the
	// current one: a single attestation carries a validator through the release cycle
	// it was made in plus the one after, going stale only once a third cycle begins.
	// A single inflated attestation (e.g. "99.9.9") still cannot grant a permanent
	// exemption, since it goes stale once the required version has advanced far enough.
	minAttestedEpoch uint32
}

// isSatisfiedBy reports whether the validator's attestation fulfills the active requirement
func (e versionEnforcement) isSatisfiedBy(val *ValidatorData) bool {
	return val.AttestedEpoch >= e.minAttestedEpoch &&
		versionSatisfies(val.AttestedVersion, e.required)
}

// validateVersionsByEpochs enforces, on a non-empty table, the same shape
// headerCheck.headerIntegrityVerifier requires of the release-shipped
// versions.versionsByEpochs config: the earliest entry must start at epoch 0,
// StartEpoch values must be strictly increasing, and every version string must respect
// the length cap. Unlike headerCheck, an empty (or nil) table is accepted here rather
// than rejected, since it simply disables version enforcement (requiredVersionForEpoch
// reports no requirement) rather than being a config error for this KApp specifically.
// requiredVersionForEpoch tolerates an unsorted or malformed table silently (it just
// resolves ambiguous entries rather than failing), so this runs once at construction to
// catch a misconfigured table before enforcement activity depends on it.
func validateVersionsByEpochs(versionsByEpochs []config.VersionByEpochs) error {
	if len(versionsByEpochs) == 0 {
		return nil
	}

	sorted := make([]config.VersionByEpochs, len(versionsByEpochs))
	copy(sorted, versionsByEpochs)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].StartEpoch < sorted[j].StartEpoch
	})

	if sorted[0].StartEpoch != 0 {
		return fmt.Errorf("%w: first entry must start at epoch 0", common.ErrInvalidVersionsByEpochs)
	}

	for i, entry := range sorted {
		if len(entry.Version) > core.MaxSoftwareVersionLengthInBytes {
			return fmt.Errorf("%w: version %q exceeds max length", common.ErrInvalidVersionsByEpochs, entry.Version)
		}
		if i > 0 && sorted[i-1].StartEpoch >= entry.StartEpoch {
			return fmt.Errorf("%w: duplicate or non-increasing StartEpoch at %d", common.ErrInvalidVersionsByEpochs, entry.StartEpoch)
		}
	}

	return nil
}

// requiredVersionForEpoch returns the version required for the given epoch based on the
// versions.versionsByEpochs configuration, the minimum epoch an attestation must have
// been made in to count for it, and whether a specific version is required at all.
// A wildcard or missing entry means no requirement (mechanism stays dormant).
//
// NOTE: this table is the same release-shipped config validated and consumed by
// headerCheck.headerIntegrityVerifier; both lookups must keep agreeing on which
// entry covers an epoch.
func (v *validatorsKApp) requiredVersionForEpoch(epoch uint32) (string, uint32, bool) {
	current := -1
	previous := -1
	for i, entry := range v.versionsByEpochs {
		if entry.StartEpoch > epoch {
			continue
		}
		if current < 0 || entry.StartEpoch > v.versionsByEpochs[current].StartEpoch {
			previous = current
			current = i
			continue
		}
		if previous < 0 || entry.StartEpoch > v.versionsByEpochs[previous].StartEpoch {
			previous = i
		}
	}
	if current < 0 {
		return "", 0, false
	}

	version := v.versionsByEpochs[current].Version
	if version == versionWildcard || len(version) == 0 {
		return "", 0, false
	}

	minAttestedEpoch := uint32(0)
	if previous >= 0 {
		minAttestedEpoch = v.versionsByEpochs[previous].StartEpoch
	}

	return version, minAttestedEpoch, true
}

// parseSemver parses "v1.2.3", "1.2.3", "1.2" or "1" into numeric components plus the
// pre-release identifier suffix ("rc1" from "-rc1"), if any — empty means no pre-release
// suffix is present. Build metadata ("+meta") is ignored.
func parseSemver(version string) ([3]uint64, string, bool) {
	var out [3]uint64

	trimmed := strings.TrimSpace(version)
	trimmed = strings.TrimPrefix(trimmed, "v")
	trimmed = strings.TrimPrefix(trimmed, "V")

	if idx := strings.IndexByte(trimmed, '+'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	prerelease := ""
	if idx := strings.IndexByte(trimmed, '-'); idx >= 0 {
		prerelease = trimmed[idx+1:]
		trimmed = trimmed[:idx]
	}

	parts := strings.Split(trimmed, ".")
	if len(parts) == 0 || len(parts) > 3 {
		return out, "", false
	}

	for i, part := range parts {
		number, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return out, "", false
		}
		out[i] = number
	}

	return out, prerelease, true
}

// comparePrerelease orders two semver pre-release identifier strings per semver.org
// section 11.4: dot-separated fields compare left to right, numeric fields compare
// numerically, alphanumeric fields compare as ASCII strings, a numeric field always has
// lower precedence than an alphanumeric one, and when all shared fields are equal the
// side with more fields has higher precedence. Returns <0 if a<b, 0 if equal, >0 if a>b.
func comparePrerelease(a, b string) int {
	aFields := strings.Split(a, ".")
	bFields := strings.Split(b, ".")

	for i := 0; i < len(aFields) && i < len(bFields); i++ {
		af, bf := aFields[i], bFields[i]
		if af == bf {
			continue
		}

		aNum, aIsNum := parseUintField(af)
		bNum, bIsNum := parseUintField(bf)
		switch {
		case aIsNum && bIsNum:
			switch {
			case aNum < bNum:
				return -1
			case aNum > bNum:
				return 1
			default:
				continue
			}
		case aIsNum:
			return -1 // numeric identifiers always have lower precedence
		case bIsNum:
			return 1
		case af < bf:
			return -1
		default:
			return 1
		}
	}

	return len(aFields) - len(bFields)
}

func parseUintField(s string) (uint64, bool) {
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

// versionSatisfies returns true when the attested version fulfills the required one:
// semantic compare (attested >= required) when both parse as versions, exact match
// otherwise. On equal numeric components: a release attestation always satisfies a
// pre-release requirement, a pre-release attestation never satisfies a release
// requirement (semver: 1.9.0-rc1 < 1.9.0), and when both carry a pre-release suffix the
// identifiers themselves are compared per comparePrerelease (so e.g. "-rc2" satisfies
// "-rc1" but not the reverse).
func versionSatisfies(attested, required string) bool {
	if attested == required {
		return true
	}

	attestedParts, attestedPre, okAttested := parseSemver(attested)
	requiredParts, requiredPre, okRequired := parseSemver(required)
	if !okAttested || !okRequired {
		return false
	}

	for i := 0; i < len(attestedParts); i++ {
		if attestedParts[i] != requiredParts[i] {
			return attestedParts[i] > requiredParts[i]
		}
	}

	switch {
	case attestedPre == "":
		return true
	case requiredPre == "":
		return false
	default:
		return comparePrerelease(attestedPre, requiredPre) >= 0
	}
}

// versionTally holds the electable-population counts computeVersionEnforcement's guards
// are evaluated against.
type versionTally struct {
	electable int
	satisfied int
	// elected/electedSatisfied count the electable sublist alone (not eligible), so
	// demotion can be refused if it would empty the elected list specifically — see
	// preservesElectedList in computeVersionEnforcement.
	elected          int
	electedSatisfied int
}

// tallyElectableVersions counts, over validatorInfos, how many validators are currently
// electable and how many of those satisfy enforcement. It re-derives "currently electable"
// from each validator's live peer account rather than trusting info.List: validatorInfos is
// a snapshot taken at epoch-start, and a validator can be jailed or otherwise reclassified
// by earlier end-of-epoch processing (e.g. the ratings pass) before this runs later in the
// same boundary — counting that stale entry would inflate both guards with a validator that
// will not actually remain in the electable population this boundary protects.
func (v *validatorsKApp) tallyElectableVersions(
	app state.KAppAccountHandler,
	validatorInfos []*state.ValidatorInfo,
	enforcement versionEnforcement,
) versionTally {
	var tally versionTally
	counted := make(map[string]struct{}, len(validatorInfos))

	for _, info := range validatorInfos {
		// A rotated BLS key stays in validatorInfos, revoked but still on its old list
		// (the reset skips revoked keys), and every entry resolves to the owner's live
		// key below: without this skip and the per-owner dedup, each rotation would count
		// the same validator again (as countSeats avoids for the election tracker).
		if info.IsPubKeyRevoked {
			continue
		}
		switch info.List {
		case string(core.ElectedList), string(core.EligibleList):
		default:
			continue
		}
		if _, ok := counted[string(info.OwnerAddress)]; ok {
			continue
		}
		counted[string(info.OwnerAddress)] = struct{}{}
		// isElectedSnapshot is only the fallback classification used when the live peer
		// account can't be loaded below; a successful load always takes precedence.
		isElectedSnapshot := info.List == string(core.ElectedList)

		val, err := v.getValidator(app, info.OwnerAddress)
		if err != nil {
			// counted as not satisfied but still electable (fail-closed: an unreadable
			// record must not shrink the guards' denominator, or a validator we can't
			// vouch for could inflate the satisfied ratio by disappearing from it
			// entirely), logged so guard undercounts are diagnosable
			log.Warn("version enforcement: cannot load validator data",
				"ownerAddress", info.OwnerAddress,
				"error", err,
			)
			tally.electable++
			if isElectedSnapshot {
				tally.elected++
			}
			continue
		}

		peerAcc, err := v.loadPeerAccount(val.BlsPubKey)
		if err != nil {
			log.Warn("version enforcement: cannot load peer account",
				"ownerAddress", info.OwnerAddress,
				"error", err,
			)
			tally.electable++
			if isElectedSnapshot {
				tally.elected++
			}
			continue
		}
		isElected := peerAcc.GetList() == state.List_elected
		switch peerAcc.GetList() {
		case state.List_elected, state.List_eligible:
		default:
			continue
		}

		tally.electable++
		if isElected {
			tally.elected++
		}
		if enforcement.isSatisfiedBy(val) {
			tally.satisfied++
			if isElected {
				tally.electedSatisfied++
			}
		}
	}

	return tally
}

// versionEnforcementForElection computes the epoch's version enforcement and withholds new
// demotions when there is no election tracker (fixAuditChangesV7 not active, or no node
// minimum configured): version demotions are only ever applied under its seat budget.
func (v *validatorsKApp) versionEnforcementForElection(
	app state.KAppAccountHandler,
	validatorInfos []*state.ValidatorInfo,
	targetEpoch uint32,
	tracker *electionTracker,
) versionEnforcement {
	enforcement := v.computeVersionEnforcement(app, validatorInfos, targetEpoch)
	if enforcement.demote && tracker == nil {
		log.Warn("version demotion skipped: no election tracker for this epoch",
			"targetEpoch", targetEpoch)
		enforcement.demote = false
	}

	return enforcement
}

// computeVersionEnforcement decides, once per end-of-epoch processing, whether validators
// without a satisfying attested version should be demoted to the observer list when
// preparing the lists for targetEpoch. Demotion requires the versionAttestation fork to
// be active, a non-wildcard required version for targetEpoch, and three safety guards over
// the electable population (elected + eligible — see tallyElectableVersions):
//
//  1. supermajority: at least 2/3 of the electable set already attested a satisfying
//     version, bounding demotion to less than 1/3 of the consensus-carrying validators;
//  2. floor: the attested validators alone can still satisfy the nodes shuffler's
//     minimum electable count (minElectableNodes, from genesis MinNumberOfNodes);
//  3. elected list preserved: at least one currently-elected validator satisfies the
//     requirement whenever the elected sublist is non-empty, so demotion can never empty
//     it outright — sharding.computeNodesConfigFromList aborts epoch preparation entirely
//     when the elected list alone is empty, and no combined elected+eligible count can
//     guarantee that on its own.
//
// Guard 3 is deliberately all-or-nothing for the epoch: if every currently-elected
// validator is unsatisfied while the eligible sublist alone still clears the supermajority,
// enforcement stays off entirely rather than demoting only the eligible ones — avoiding
// epoch preparation crashes takes priority over demoting every outdated validator promptly.
//
// Waiting/inactive/jailed validators neither count towards the guards nor get demoted.
func (v *validatorsKApp) computeVersionEnforcement(
	app state.KAppAccountHandler,
	validatorInfos []*state.ValidatorInfo,
	targetEpoch uint32,
) versionEnforcement {
	if !v.forkController.VersionAttestation() {
		return versionEnforcement{}
	}

	required, minAttestedEpoch, ok := v.requiredVersionForEpoch(targetEpoch)
	if !ok {
		return versionEnforcement{}
	}

	enforcement := versionEnforcement{
		active:           true,
		required:         required,
		minAttestedEpoch: minAttestedEpoch,
	}

	tally := v.tallyElectableVersions(app, validatorInfos, enforcement)

	hasSupermajority := tally.electable > 0 &&
		tally.satisfied*versionEnforcementDenominator >= tally.electable*versionEnforcementNumerator
	holdsFloor := v.minElectableNodes == 0 || uint32(tally.satisfied) >= v.minElectableNodes // #nosec G115
	preservesElectedList := tally.elected == 0 || tally.electedSatisfied > 0

	if !hasSupermajority || !holdsFloor || !preservesElectedList {
		log.Info("version demotion skipped: safety guards not met",
			"requiredVersion", required,
			"targetEpoch", targetEpoch,
			"electable", tally.electable,
			"satisfied", tally.satisfied,
			"elected", tally.elected,
			"electedSatisfied", tally.electedSatisfied,
			"minElectableNodes", v.minElectableNodes,
			"hasSupermajority", hasSupermajority,
			"holdsFloor", holdsFloor,
			"preservesElectedList", preservesElectedList,
		)
		return enforcement
	}

	log.Info("version demotion active",
		"requiredVersion", required,
		"targetEpoch", targetEpoch,
		"electable", tally.electable,
		"satisfied", tally.satisfied,
	)

	enforcement.demote = true

	return enforcement
}
