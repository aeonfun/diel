package ledger

import "syscall"

func changeTimespec(st *syscall.Stat_t) syscall.Timespec { return st.Ctimespec }
