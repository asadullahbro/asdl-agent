package mesh

func openLink(string) (*link, error) { return builtIn("utun") } // macOS picks the number

func (l *link) removeKernel() {}

func (l *link) setAddress(cfg *Config) error {
	if err := command("ifconfig", l.iface, "inet", cfg.Address.String(), cfg.Address.Addr().String(), "alias"); err != nil {
		return err
	}
	if err := command("ifconfig", l.iface, "up"); err != nil {
		return err
	}
	for _, a := range cfg.AllowedIPs {
		_ = command("route", "-q", "-n", "delete", "-inet", a.String()) // one left by an earlier tunnel
		if err := command("route", "-q", "-n", "add", "-inet", a.String(), "-interface", l.iface); err != nil {
			return err
		}
	}
	return nil
}
