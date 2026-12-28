package main

import (
	"golang.org/x/sys/windows/svc"
)

const serviceName = "XILighting"

type winService struct {
	root string
	err  error
}

// service is what Windows starts at boot, before anyone signs in.
func service(root string) error {
	s := &winService{root: root}
	if err := svc.Run(serviceName, s); err != nil {
		return err
	}
	return s.err
}

func (s *winService) Execute(_ []string, asks <-chan svc.ChangeRequest, says chan<- svc.Status) (bool, uint32) {
	const accepts = svc.AcceptStop | svc.AcceptShutdown
	says <- svc.Status{State: svc.StartPending}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		s.err = keep(s.root, false, stop)
		close(done)
	}()
	says <- svc.Status{State: svc.Running, Accepts: accepts}
	for {
		select {
		case <-done: // only when it couldn't even start: Windows starts it again (see install)
			return false, 1
		case ask := <-asks:
			switch ask.Cmd {
			case svc.Interrogate:
				says <- ask.CurrentStatus
			case svc.Stop, svc.Shutdown:
				says <- svc.Status{State: svc.StopPending, WaitHint: 15000}
				close(stop)
				<-done
				return false, 0
			}
		}
	}
}
