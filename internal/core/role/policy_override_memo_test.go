package role

import (
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

func mapPointer(m map[string]rolePolicyOverride) uintptr { return reflect.ValueOf(m).Pointer() }

func uploadableTypesPolicy(types string) datatypes.JSON {
	return datatypes.JSON(`{"uploadableFileTypes":{"useDefault":false,"priority":0,"value":[` + types + `]}}`)
}

// The policies of a role are decoded once, however often its row is copied,
// and again when they change.
func TestPolicyOverrideMemo_DecodesOncePerContent(t *testing.T) {
	var m policyOverrideMemo
	r := &model.Role{ID: "r1", Policies: uploadableTypesPolicy(`"image/png"`)}
	first := m.of(r)
	require.Len(t, first, 1)
	assert.Equal(t, mapPointer(first), mapPointer(m.of(cloneRole(r))))

	// 覚えた生の JSON は写しなので、渡した行を書き換えても古い解析結果に当たらない。
	copy(r.Policies, uploadableTypesPolicy(`"image/gif"`))
	assert.Equal(t, []any{"image/gif"}, m.of(r)["uploadableFileTypes"].Value)

	assert.Nil(t, m.of(&model.Role{ID: "r1"}))
	assert.Nil(t, m.of(&model.Role{ID: "r1", Policies: datatypes.JSON(`[]`)}), "undecodable policies stay nil")
}

func TestPolicyOverrideMemo_IsBounded(t *testing.T) {
	var m policyOverrideMemo
	for i := range 2*maxPolicyOverrideMemoEntries + 1 {
		m.of(&model.Role{ID: fmt.Sprint(i), Policies: datatypes.JSON(`{}`)})
		require.LessOrEqual(t, len(m.entries), maxPolicyOverrideMemoEntries)
	}
}

// Resolving policies uses the memo, and a caller that modifies the resolved
// list does not change what the next caller gets.
func TestGetUserPolicies_SharesDecodedOverridesSafely(t *testing.T) {
	roleRepo := testutil.NewMockRoleRepository()
	require.NoError(t, roleRepo.Create(&model.Role{ID: "r1", Name: "r1", Target: model.RoleTargetManual, Policies: uploadableTypesPolicy(`"image/png","video/mp4"`)}))
	assignRepo := testutil.NewMockRoleAssignmentRepository(roleRepo)
	require.NoError(t, assignRepo.Create(&model.RoleAssignment{ID: "a1", UserID: "u1", RoleID: "r1"}))
	svc := NewService(roleRepo, assignRepo, testutil.NewMockMetaRepository(), nil)
	want := []string{"image/png", "video/mp4"}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				got, ok := svc.GetUserPolicies("u1")["uploadableFileTypes"].([]string)
				if !assert.True(t, ok) || !assert.Equal(t, want, got) {
					return
				}
				got[0] = "changed"
				svc.BoolPolicyMayBeFalse(PolicyCanPublicNote)
			}
		})
	}
	wg.Wait()

	entry, ok := svc.policyOverrides.entries["r1"]
	require.True(t, ok)
	roles, err := svc.GetUserRoles("u1")
	require.NoError(t, err)
	inputs := svc.newRolePolicyInputs(roles)
	require.Len(t, inputs, 1)
	assert.Equal(t, mapPointer(entry.overrides), mapPointer(inputs[0].overrides))
}
