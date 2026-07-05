package main

//sigo:export wake runtime.wake
func wake(t uint64)

func alarm(t uint64) {
	// t is the HAL's extended 64-bit timer tick.
	wake(t * timescale)
}

//sigo:export nanotime runtime.nanotime
func nanotime() uint64 {
	return TIM2.Tick() * timescale
}

//sigo:export addsleep runtime.addsleep
func addsleep(deadline uint64) {
	// Convert nanoseconds to timer ticks, rounding upward.
	target := deadline / timescale
	if deadline%timescale != 0 {
		target++
	}
	TIM2.SetOneShot(target, alarm)
}
