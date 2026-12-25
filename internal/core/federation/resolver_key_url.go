package federation

import (
	"fmt"

	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// keyURLStubError is returned by fetchActor when the fetched document names
// another URI as its id and has no inbox, so it is not the actor document
// itself but a pointer to it.
//
// keyId が fragment ではなく path で終わる実装 (GoToSocial の
// `https://<host>/users/<name>/main-key`) は、その URL で id・type・
// preferredUsername・publicKey だけの文書を返し、全体は id の URL から取らせる。
// ErrInvalidActor を包むので、辿らない呼び出し元では今までどおり不正な文書として
// 扱われる。
type keyURLStubError struct {
	actorURI string // 文書の id。文書を返したホストと同じことは確かめてある
}

func (e *keyURLStubError) Error() string {
	return fmt.Sprintf("%v: the document has no inbox and points to %q", ErrInvalidActor, truncateRunes(e.actorURI, userURIMaxRunes))
}

func (e *keyURLStubError) Unwrap() error { return ErrInvalidActor }

// findKnownActor returns the stored actor that uri names, with the actor's own
// URI: uri is either that URI or, for a keyId without a fragment, the URL of
// the actor's public key. It returns repository.ErrNotFound when neither
// matches.
//
// 本家は署名者を keyId で引く (ApDbResolverService.getAuthUserFromKeyId)。鍵の URL を
// 保存した鍵から引かないと、受信のたびに鍵の URL を相手へ取りに行く。鍵の keyId は
// 持ち主の actor と同じホストのものだけを保存しているが (fetchActor)、読むときにも
// 確かめる。
func (r *Resolver) findKnownActor(uri string) (*model.User, string, error) {
	u, err := r.userRepo.FindByURI(uri)
	if err == nil || !repository.IsNotFound(err) || r.publickeyRepo == nil {
		return u, uri, err
	}
	pk, err := r.publickeyRepo.FindByKeyID(uri)
	if err != nil {
		return nil, uri, err
	}
	u, err = r.userRepo.FindByID(pk.UserID)
	if err != nil {
		return nil, uri, err
	}
	if u.URI == nil || !sameDeliveryHost(*u.URI, uri) {
		return nil, uri, repository.ErrNotFound
	}
	return u, *u.URI, nil
}
