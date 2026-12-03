# function Commented-Fake {}
$single = 'filter Quoted-Fake {}'
$here = @'
function Here-Fake {}
'@
function Get-Café([string]$Name) {
    # braces in strings are not structure
    "café }"
    function Nested-Fake {}
}
filter Select-Accent {
    param([string]$Name)
    $Name
}
function script:Get-Scoped {}
function Empty-Test {}
if ($false) {
    function Conditional-Fake {}
}
$object = { function Anonymous-Fake {} }
class Example { [string] Speak() { return 'ok' } }
FUNCTION global:Get-Item.Name {}
Filter local:Select-Item {}
function private:José-Name {}
