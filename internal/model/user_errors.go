package model

import "errors"

// ErrEmailInUse is returned when another confirmed account already uses the
// email address.
//
// repository と testutil のモックが同じ値を返せるよう、両方が import する model に置く。
var ErrEmailInUse = errors.New("email is used by another confirmed account")
