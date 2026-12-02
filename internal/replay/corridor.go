// Package replay simulates multi-stop Istanbul-Ankara corridor trips using CPO and ISO 15118 simulators.
package replay

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/cpo"
	"github.com/COPUR/EV_PNC_simulator/internal/iso15118"
	"github.com/COPUR/EV_PNC_simulator/internal/mockcore"
)

const TotalRouteKm = 450.0

// CorridorStop defines one fast-charging stop along the Istanbul-Ankara O-4 corridor.
type CorridorStop struct {
	StopID       string
	Name         string
	KmFromStart  float64
	LocationID   string
	EvseUID      string
	MaxPowerKw   float64
	PncSupported bool
	Pool         string
}

// VehicleProfile defines EV battery capacity, efficiency, and SoC reserves.
type VehicleProfile struct {
	BatteryKwh          float64
	InitialSoc          float64
	ConsumptionKwhPerKm float64
	MinReserveSoc       float64
	TargetDepartureSoc  float64
}

// DefaultVehicle returns the standard 77 kWh corridor test vehicle.
func DefaultVehicle() VehicleProfile {
	return VehicleProfile{
		BatteryKwh:          77.0,
		InitialSoc:          0.85,
		ConsumptionKwhPerKm: 0.21,
		MinReserveSoc:       0.15,
		TargetDepartureSoc:  0.80,
	}
}

// DefaultIstanbulAnkaraStops returns the three default O-4 corridor stops.
func DefaultIstanbulAnkaraStops() []CorridorStop {
	return []CorridorStop{
		{StopID: "STP-SAKARYA", Name: "Sakarya Oksijen", KmFromStart: 135.0, LocationID: "LOC-SAKARYA-01", EvseUID: "TR*TRG*E30002", MaxPowerKw: 300.0, PncSupported: false, Pool: "GIREVE_CCP"},
		{StopID: "STP-DUZCE", Name: "Duzce Kaynasli", KmFromStart: 215.0, LocationID: "LOC-DUZCE-01", EvseUID: "TR*ESR*E30003", MaxPowerKw: 180.0, PncSupported: true, Pool: "GIREVE_CCP"},
		{StopID: "STP-BOLU", Name: "Bolu Highway Oksijen", KmFromStart: 255.0, LocationID: "LOC-BOLU-01", EvseUID: "TR*ZES*E30001", MaxPowerKw: 180.0, PncSupported: true, Pool: "GIREVE_CCP"},
	}
}

// TripReplayReport summarizes one multi-stop trip replay.
type TripReplayReport struct {
	Corridor              string
	TotalDistanceKm       float64
	Completed             bool
	ArrivalSoc            float64
	TotalEnergyChargedKwh float64
	TotalChargingMinutes  float64
	PncAttempts           int
	PncSuccesses          int
	FallbacksUsed         int
	Reroutes              int
	StopsCharged          []string
	Events                []map[string]any
	FailureReason         string
}

// ReplayIstanbulAnkaraTrip executes an end-to-end trip replay with optional per-EVSE fault injection.
func ReplayIstanbulAnkaraTrip(
	veh VehicleProfile,
	stops []CorridorStop,
	cert *iso15118.ContractCertificate,
	faults map[string]string,
	startTime time.Time,
) TripReplayReport {
	if veh.BatteryKwh == 0 {
		veh = DefaultVehicle()
	}
	if len(stops) == 0 {
		stops = DefaultIstanbulAnkaraStops()
	}
	route := append([]CorridorStop(nil), stops...)
	sort.Slice(route, func(i, j int) bool { return route[i].KmFromStart < route[j].KmFromStart })

	if startTime.IsZero() {
		startTime = time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	}
	now := startTime.UTC()
	ts := now.Format("2006-01-02T15:04:05Z")

	cpoSim := cpo.New(mockcore.New("cpo-replay"), "")
	for _, st := range route {
		ensureStopInCpo(cpoSim, st, ts)
		if faults[st.EvseUID] == "evse_out_of_order" {
			if _, evse := cpoSim.FindEvse(st.LocationID, st.EvseUID); evse != nil {
				evse["status"] = "OUTOFORDER"
			}
		}
	}

	soc := veh.InitialSoc
	curKm := 0.0
	var events []map[string]any
	var stopsCharged []string
	var pncAttempts, pncSuccesses, fallbacks, reroutes int
	var totalKwh, totalChargeMin float64

	for idx := 0; idx < len(route); idx++ {
		stop := route[idx]
		legKm := stop.KmFromStart - curKm
		soc -= (legKm * veh.ConsumptionKwhPerKm) / veh.BatteryKwh
		curKm = stop.KmFromStart
		now = now.Add(time.Duration(int(legKm/1.6)) * time.Minute)

		if soc < veh.MinReserveSoc {
			return TripReplayReport{
				Corridor: "Istanbul-Ankara", TotalDistanceKm: TotalRouteKm, Completed: false,
				ArrivalSoc: round4(soc), TotalEnergyChargedKwh: round3(totalKwh), TotalChargingMinutes: round2(totalChargeMin),
				PncAttempts: pncAttempts, PncSuccesses: pncSuccesses, FallbacksUsed: fallbacks, Reroutes: reroutes,
				StopsCharged: stopsCharged, Events: events,
				FailureReason: "depleted below reserve before " + stop.StopID,
			}
		}

		nextKm := TotalRouteKm
		if idx+1 < len(route) {
			nextKm = route[idx+1].KmFromStart
		}
		neededNext := ((nextKm-curKm)*veh.ConsumptionKwhPerKm)/veh.BatteryKwh + veh.MinReserveSoc
		neededDest := ((TotalRouteKm-curKm)*veh.ConsumptionKwhPerKm)/veh.BatteryKwh + veh.MinReserveSoc

		if soc >= neededDest {
			events = append(events, map[string]any{"stop": stop.StopID, "action": "pass_through", "soc": round3(soc)})
			continue
		}

		fault := faults[stop.EvseUID]
		_, evse := cpoSim.FindEvse(stop.LocationID, stop.EvseUID)
		if evse == nil || evse["status"] != "AVAILABLE" {
			if soc >= neededNext {
				reroutes++
				events = append(events, map[string]any{"stop": stop.StopID, "action": "reroute_skip", "reason": "evse_out_of_order"})
				continue
			}
			return TripReplayReport{
				Corridor: "Istanbul-Ankara", TotalDistanceKm: TotalRouteKm, Completed: false,
				ArrivalSoc: round4(soc), TotalEnergyChargedKwh: round3(totalKwh), TotalChargingMinutes: round2(totalChargeMin),
				PncAttempts: pncAttempts, PncSuccesses: pncSuccesses, FallbacksUsed: fallbacks, Reroutes: reroutes,
				StopsCharged: stopsCharged, Events: events,
				FailureReason: "stranded at " + stop.StopID + ": EVSE unavailable and cannot reach next stop",
			}
		}

		authMethod := "APP_USER"
		if stop.PncSupported && cert != nil {
			pncAttempts++
			poolObj := iso15118.DefaultPool(cert.Pool)
			if fault == "pnc_pool_unreachable" {
				poolObj.Reachable = false
			}
			if fault == "pnc_cert_revoked" {
				poolObj.RevokedSerials[cert.SerialNumber] = true
			}
			res := iso15118.RunPncHandshake(
				iso15118.DefaultSeccConfig(stop.EvseUID),
				cert,
				map[string]*iso15118.CertificatePool{cert.Pool: poolObj},
				now,
				"app_start",
			)
			if res.Outcome == "success" {
				pncSuccesses++
				authMethod = "ISO_15118_PNC"
				events = append(events, map[string]any{"stop": stop.StopID, "action": "pnc_success", "pool": cert.Pool})
			} else {
				fallbacks++
				if res.FailureClass == "certificate_expired_or_revoked" {
					authMethod = "GUEST"
				} else {
					authMethod = "APP_USER"
				}
				events = append(events, map[string]any{
					"stop": stop.StopID, "action": "pnc_fallback",
					"failure_class": res.FailureClass, "fallback": authMethod,
				})
			}
		}

		if fault == "cpo_command_rejected" {
			reroutes++
			events = append(events, map[string]any{"stop": stop.StopID, "action": "reroute_skip", "reason": "cpo_command_rejected"})
			continue
		}

		cmdRes, sess := cpoSim.StartSession(stop.LocationID, stop.EvseUID, map[string]any{"uid": "TOK-" + stop.StopID, "type": authMethod}, "", now)
		if cmdRes != "ACCEPTED" || sess == nil {
			reroutes++
			events = append(events, map[string]any{"stop": stop.StopID, "action": "reroute_skip", "reason": "start_session_rejected"})
			continue
		}

		deltaSoc := math.Max(0.0, veh.TargetDepartureSoc-soc)
		kwh := round3(deltaSoc * veh.BatteryKwh)
		chargeMin := math.Max(5.0, round2((kwh/math.Min(stop.MaxPowerKw, 150.0))*60.0))
		now = now.Add(time.Duration(int(chargeMin)) * time.Minute)
		sid, _ := sess["id"].(string)
		stopRes, cdr := cpoSim.StopSession(sid, kwh, int(chargeMin), 8.5, now)
		if stopRes != "ACCEPTED" || cdr == nil {
			return TripReplayReport{
				Corridor: "Istanbul-Ankara", TotalDistanceKm: TotalRouteKm, Completed: false,
				ArrivalSoc: round4(soc), TotalEnergyChargedKwh: round3(totalKwh), TotalChargingMinutes: round2(totalChargeMin),
				PncAttempts: pncAttempts, PncSuccesses: pncSuccesses, FallbacksUsed: fallbacks, Reroutes: reroutes,
				StopsCharged: stopsCharged, Events: events,
				FailureReason: "failed to stop session at " + stop.StopID,
			}
		}

		soc += kwh / veh.BatteryKwh
		totalKwh += kwh
		totalChargeMin += chargeMin
		stopsCharged = append(stopsCharged, stop.StopID)
		events = append(events, map[string]any{
			"stop": stop.StopID, "action": "charged",
			"auth_method": authMethod, "kwh": kwh, "cdr_id": cdr["id"],
		})
	}

	finalKm := TotalRouteKm - curKm
	soc -= (finalKm * veh.ConsumptionKwhPerKm) / veh.BatteryKwh
	completed := soc >= veh.MinReserveSoc
	failReason := ""
	if !completed {
		failReason = "arrived below reserve SoC"
	}
	return TripReplayReport{
		Corridor: "Istanbul-Ankara", TotalDistanceKm: TotalRouteKm, Completed: completed,
		ArrivalSoc: round4(soc), TotalEnergyChargedKwh: round3(totalKwh), TotalChargingMinutes: round2(totalChargeMin),
		PncAttempts: pncAttempts, PncSuccesses: pncSuccesses, FallbacksUsed: fallbacks, Reroutes: reroutes,
		StopsCharged: stopsCharged, Events: events, FailureReason: failReason,
	}
}

func ensureStopInCpo(sim *cpo.Simulator, stop CorridorStop, ts string) {
	loc, evse := sim.FindEvse(stop.LocationID, stop.EvseUID)
	if loc != nil && evse != nil {
		return
	}
	party := "CPO"
	if parts := strings.Split(stop.EvseUID, "*"); len(parts) > 1 {
		party = parts[1]
	}
	caps := []string{"REMOTE_START_STOP_CAPABLE"}
	if stop.PncSupported {
		caps = []string{"ISO_15118_2_PLUG_AND_CHARGE", "REMOTE_START_STOP_CAPABLE"}
	}
	sim.Locations = append(sim.Locations, map[string]any{
		"country_code": "TR", "party_id": party, "id": stop.LocationID, "publish": true,
		"name": stop.Name, "address": "O-4 Anadolu Otoyolu", "city": strings.Fields(stop.Name)[0],
		"country": "TUR", "coordinates": map[string]any{"latitude": "40.7700", "longitude": "31.1600"},
		"evses": []map[string]any{
			{
				"uid": stop.EvseUID, "evse_id": stop.EvseUID, "status": "AVAILABLE",
				"capabilities": caps,
				"connectors": []map[string]any{
					{"id": "1", "standard": "IEC_62196_T2_COMBO", "format": "CABLE", "power_type": "DC",
						"max_voltage": 920, "max_amperage": 400, "max_electric_power": int(stop.MaxPowerKw * 1000),
						"tariff_ids": []string{"TAR-TR-DC-180"}, "last_updated": ts},
				},
				"last_updated": ts,
			},
		},
		"time_zone": "Europe/Istanbul", "last_updated": ts,
	})
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }
