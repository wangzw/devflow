package ledger

func deriveDeps(b book, id ItemID) ([]Dependency, *Blocking) {
	return nil, nil
}

func stepMet(b book, id ItemID, step Step) bool {
	panic("ledger: stepMet is not implemented")
}

func cycle(b book, add []bookDep) ([]ItemID, bool) {
	panic("ledger: cycle is not implemented")
}
