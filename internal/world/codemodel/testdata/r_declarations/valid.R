# ghost <- function(x) x
extract <- function(x, threshold = 0L) {
  local <- function(y) y
  x[x > threshold]
}
(function(xs) { length(xs) }) -> measure
normal = function(x) x + 1
wrapped <- (function(x) x * 2)
shorthand <- \(x) x
function(x) x -> body_only
global_left <<- function(x) x
(function(x) x) ->> global_right
object$member <- function(x) x
object[["member"]] <- function(x) x
pkg::member <- function(x) x
assign("dynamic", function(x) x)
if (TRUE) { conditional <- function(x) x }
alias <- extract
"string_only <- function(x) x"
`quoted name` <- function(x) x
dup <- function(x) x
dup <- function(x) x + 1
