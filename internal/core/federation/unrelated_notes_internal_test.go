package federation

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/elythia-network/elythia/internal/activitypub"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
)

// 宛先の利用者が引けないときは、関係があるものとして受け取る (#4433)。DB の不調で
// 連合の投稿を黙って捨てない。取り込みも同じ照会で落ちるので、Process を通すと
// この分岐まで届かない。判定を直接呼んで確かめる。
func TestAddressesLocalUser_LookupFailureCountsAsRelated(t *testing.T) {
	userRepo := testutil.NewMockUserRepository()
	userRepo.Users["bob"] = &model.User{ID: "bob", Username: "bob"}
	resolver := NewResolverNilDeps(userRepo, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"), nil, nil)
	p := &Processor{resolver: resolver, userRepo: userRepo}

	assert.True(t, p.addressesLocalUser([]string{"https://example.com/users/bob"}))
	userRepo.Users["sus"] = &model.User{ID: "sus", Username: "sus", IsSuspended: true}
	assert.False(t, p.addressesLocalUser([]string{"https://example.com/users/sus"}), "凍結した利用者は数えない")
	assert.False(t, p.addressesLocalUser([]string{"https://remote.example/users/bob"}), "ローカルでない URI は引かない")

	userRepo.FindManyByIDsErr = errors.New("db down")
	assert.True(t, p.addressesLocalUser([]string{"https://example.com/users/bob"}), "照会に失敗したら受け取る")
	assert.False(t, p.addressesLocalUser(nil), "ローカルの宛先が無ければ照会しない")
}

type systemAccountsStub struct {
	ids map[string]bool
	err error
}

func (s systemAccountsStub) IsSystemAccount(id string) (bool, error) { return s.ids[id], s.err }

// システムアカウント (instance.actor など) へのメンションは数えない。読む人がおらず、
// id は署名の keyId で相手に知られているので、数えると誰にも気付かれずに通せる。
func TestAddressesLocalUser_SkipsSystemAccounts(t *testing.T) {
	userRepo := testutil.NewMockUserRepository()
	userRepo.Users["ia"] = &model.User{ID: "ia", Username: "instance.actor"}
	userRepo.Users["bob"] = &model.User{ID: "bob", Username: "bob"}
	resolver := NewResolverNilDeps(userRepo, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"), nil, nil)
	p := &Processor{resolver: resolver, userRepo: userRepo, systemAccounts: systemAccountsStub{ids: map[string]bool{"ia": true}}}

	assert.False(t, p.addressesLocalUser([]string{"https://example.com/users/ia"}), "システムアカウントだけ")
	assert.True(t, p.addressesLocalUser([]string{"https://example.com/users/ia", "https://example.com/users/bob"}))

	p.systemAccounts = systemAccountsStub{err: errors.New("db down")}
	assert.True(t, p.addressesLocalUser([]string{"https://example.com/users/ia"}), "照会に失敗したら受け取る")
}

// 引く宛先は maxRelationAddresses 件までにする。並べるだけで大きな IN 句を作らせない。
func TestAddressesLocalUser_CapsLookups(t *testing.T) {
	userRepo := testutil.NewMockUserRepository()
	resolver := NewResolverNilDeps(userRepo, testutil.NewMockNoteRepository(), activitypub.NewURLBuilder("https://example.com"), nil, nil)
	p := &Processor{resolver: resolver, userRepo: userRepo}
	hrefs := make([]string, 0, maxRelationAddresses+1)
	for i := 0; i < maxRelationAddresses; i++ {
		hrefs = append(hrefs, "https://example.com/users/ghost"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	// 上限の次に実在する利用者を置く。上限で切るので見つからない。
	userRepo.Users["bob"] = &model.User{ID: "bob", Username: "bob"}
	hrefs = append(hrefs, "https://example.com/users/bob")
	assert.False(t, p.addressesLocalUser(hrefs))
	assert.True(t, p.addressesLocalUser(hrefs[maxRelationAddresses-1:]))
}
