module github.com/ellanetworks/core/decoder

go 1.26.5

require (
	github.com/ellanetworks/core/lppa v0.0.0-00010101000000-000000000000
	github.com/ellanetworks/core/nas v0.0.0-00010101000000-000000000000
	github.com/ellanetworks/core/ngap v0.0.0-00010101000000-000000000000
	github.com/ellanetworks/core/nrppa v0.0.0-00010101000000-000000000000
	github.com/ellanetworks/core/per v0.0.0-00010101000000-000000000000
	github.com/ellanetworks/core/s1ap v0.0.0-00010101000000-000000000000
)

replace github.com/ellanetworks/core/lppa => ../lppa

replace github.com/ellanetworks/core/nas => ../nas

replace github.com/ellanetworks/core/ngap => ../ngap

replace github.com/ellanetworks/core/nrppa => ../nrppa

replace github.com/ellanetworks/core/per => ../per

replace github.com/ellanetworks/core/s1ap => ../s1ap
