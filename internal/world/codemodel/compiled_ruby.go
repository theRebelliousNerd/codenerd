package codemodel

import sitter "github.com/smacker/go-tree-sitter"

func rubyDeclarations(n *sitter.Node, src []byte) []compiledDecl {
	d := compiledDecl{body: n.ChildByFieldName("body")}
	switch n.Type() {
	case "class", "module":
		d.name = n.ChildByFieldName("name")
		d.kind, d.descend = KindClass, true
		if n.Type() == "module" {
			d.kind = KindNamespace
		}
	case "assignment":
		d.name = n.ChildByFieldName("left")
		if d.name == nil || (d.name.Type() != "constant" && d.name.Type() != "scope_resolution") {
			return nil
		}
		d.kind = KindConst
	case "method":
		d.name, d.kind = n.ChildByFieldName("name"), KindMethod
	case "singleton_method", "singleton_class":
		receiver := n.ChildByFieldName("object")
		if n.Type() == "singleton_class" {
			receiver = n.ChildByFieldName("value")
			d.descend = true
		} else {
			d.name, d.kind = n.ChildByFieldName("name"), KindMethod
		}
		if receiver == nil {
			return nil
		}
		if receiver.Type() == "self" {
			d.ownerSuffix = "self"
		} else {
			receiverKey, absolute := rubyConstantScope(receiver, src)
			if receiverKey == "" {
				return nil
			}
			d.ownerSuffix, d.absoluteOwner = compiledOwner(receiverKey, "self"), absolute
		}
	default:
		return nil
	}
	if d.name != nil && d.name.Type() == "scope_resolution" {
		scope := d.name.ChildByFieldName("scope")
		d.ownerSuffix, d.absoluteOwner = rubyConstantScope(scope, src)
		if scope != nil && d.ownerSuffix == "" {
			return nil
		}
		d.name = d.name.ChildByFieldName("name")
	}
	return []compiledDecl{d}
}

// rubyConstantScope retains written constant chains. A leading :: anchors the
// chain at the root. Runtime constant lookup can choose a different target.
func rubyConstantScope(n *sitter.Node, src []byte) (key string, absolute bool) {
	if n == nil {
		return "", true
	}
	switch n.Type() {
	case "constant":
		return n.Content(src), false
	case "scope_resolution":
		name := n.ChildByFieldName("name")
		if name == nil || name.Type() != "constant" {
			return "", false
		}
		scope := n.ChildByFieldName("scope")
		key, absolute = rubyConstantScope(scope, src)
		if scope != nil && key == "" {
			return "", false
		}
		return compiledOwner(key, name.Content(src)), absolute
	}
	return "", false
}
