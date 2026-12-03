package world

import "codenerd/internal/world/codemodel"

// DetectLanguage determines the programming language from file extension.
func DetectLanguage(path string) string {
	switch lang := modelWorldLanguage(path); lang {
	case codemodel.LangGo, codemodel.LangPython, codemodel.LangJavaScript, codemodel.LangTypeScript, codemodel.LangRust:
		return lang
	default:
		return ""
	}
}

func modelWorldLanguage(path string) string {
	lang := codemodel.LanguageOf(path)
	if lang == codemodel.LangTSX {
		return codemodel.LangTypeScript
	}
	return lang
}
