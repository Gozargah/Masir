package main

func stopOfflineService() error {
	s, err := currentLinuxService()
	if err != nil {
		return err
	}
	return s.do(s.Stop())
}

func startOfflineService() error {
	s, err := currentLinuxService()
	if err != nil {
		return err
	}
	return s.do(s.Start())
}
