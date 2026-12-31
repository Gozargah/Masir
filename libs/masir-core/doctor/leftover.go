package doctor

import "github.com/Gozargah/Masir/libs/masir-core/leftover"

// leftBehind is the problem with what a killed daemon left. Whoever has only the app gets rid
// of it with the tunnel, whose daemon cleans up as it starts.
func leftBehind(env Env, left leftover.Found) Result {
	const fix = "Turn Masir's tunnel on: it cleans up as it starts. You can turn it off again right away."
	if !left.DNS {
		return Result{State: Warn, Detail: env.words(left.Problem(), "An earlier Masir was cut short and left some routes behind. They do no harm, but they don't belong there."),
			Fix: env.words(leftover.Fix, fix)}
	}
	return Result{State: Fail, Detail: env.words(left.Problem(), "An earlier Masir was cut short and left its DNS setting behind, so names don't resolve and the internet looks down."),
		Fix: env.words(leftover.Fix, fix)}
}
