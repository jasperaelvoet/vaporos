package userapps

import "github.com/jasperaelvoet/vaporos/internal/extensions"

// helper is the built-in owner apps' part of `vos ext launch` and of
// vosd's dispatcher messages: the launch hook and the sentences. It
// registers like an extension's helper; internal/extensions/all links it
// into vos.
type helper struct{ extensions.NopHelper }

var _ extensions.KeyedMessageWords = helper{}

func init() { extensions.RegisterHelper(extensions.BuiltinAppsOwner, helper{}) }
