# MikroTik Remote Hook Script (RouterOS 7)
# Fetches parameter state from a remote server and enables/disables
# rules tagged with "hook:<param-name>" in their comment or name fields.
#
# Setup:
#   1. Edit url and token below, then import:
#        /tool/fetch url="http://your-server:8080/mikrotik/remote-hook.rsc" dst-path=remote-hook.rsc
#        /system/script add name=remote-hook source=[/file/get remote-hook.rsc contents]
#   2. Create scheduler:
#        /system/scheduler add name=remote-hook interval=1m on-event="/system/script/run remote-hook"
#
# Firewall rules:   set comment to "hook:<param-name>"  (enabled=true → rule active → blocks traffic)
# Kid-control:      set name to "hook:<param-name>"     (enabled=true → rule disabled → child unrestricted)
#                   Kid-control has INVERTED logic: disabling the kid-control rule
#                   removes schedule restrictions, giving the child full access.
# DNS static:       set comment to "hook:<param-name>"  (enabled=true → entry active,
#                   DNS cache is flushed once per cycle after a toggle)
#
# Service templates (/mikrotik/templates.rsc, auto-imported below) block by
# firewall drop rules tagged hook:<id> scoped to src-address-list=kids-devices;
# their dns/static FWD entries are always-on harvesters tagged tpl:<id>, never
# hook: (see CLAUDE.md — never generate LAN-wide NXDOMAIN).
#
# Param names must match ^[A-Za-z0-9_.-]+$ (the server enforces it): they go
# into http headers where a comma is the header separator.

# --- Configuration (edit these) ---
:local url "http://your-server:8080/api/state"
:local token ""
:local scriptVersion "27"

# Set by applyRule when a /ip/dns/static entry actually changes state.
# Used after the main scan to flush DNS cache at most once per cycle.
:global remoteHookDnsFlushNeeded
:set remoteHookDnsFlushNeeded false
:local scriptName "remote-hook"

# --- Fetch state from server (in memory, no disk writes) ---
# X-Seen-Params reports hook tags found during the PREVIOUS run (one cycle
# behind) — the server uses it to warn about params with no rule on router.
# CRITICAL: comma is the HEADER SEPARATOR in http-header-field, so the
# value must never contain one — tags are joined with ";" (a comma-joined
# value bricked every fetch in v21/v22). Guards: type, sane length, no
# commas (legacy value from v21/v22). No && with possibly-unset globals —
# RouterOS does not short-circuit; nested :if only.
# "-" = scan ran and found nothing (server clears its stale list); no
# header at all = not known yet (first run after reboot/install).
:local content ""
:local seenHdr ""
:global remoteHookSeen
:if ([:typeof $remoteHookSeen] = "str") do={
    :if ([:len $remoteHookSeen] = 0) do={
        :set seenHdr ",X-Seen-Params: -"
    } else={
        :if ([:len $remoteHookSeen] < 400) do={
            :if ([:typeof [:find $remoteHookSeen ","]] != "num") do={
                :set seenHdr ",X-Seen-Params: $remoteHookSeen"
            } else={
                :log warning "remote-hook: seen-params has a comma, not reported"
            }
        } else={
            :log warning "remote-hook: seen-params too long, not reported"
        }
    }
}

# X-Kid-Schedule reports the schedule of kid-control users tagged hook:*
# so the UI can show today's allowed windows. Per user:
#   <param>/<flags>/<mon>/<tue>/<wed>/<thu>/<fri>/<sat>/<sun>
# users ";"-joined, flags: d=disabled p=paused, a day is
# "<startMin>-<endMin>" ranges "+"-joined (allowed + tur-* unlimited),
# "" = no access that day, "?" = unparseable; "-" = no hook:* users.
# Only [0-9a-z/;+?-] plus validated param names — NEVER a comma (header
# separator) or colon. A user with an unsafe name is skipped; users past
# the size cap are left out. Any failure here only drops the header —
# the fetch must still run.
:local kidHdr ""
:do {
    :local rangeMin do={
        :local r [:tostr $v]
        :if ([:len $r] = 0) do={ :return "" }
        :local dash [:find $r "-"]
        :if ([:typeof $dash] != "num") do={ :return "?" }
        :local a [:totime [:pick $r 0 $dash]]
        :local b [:totime [:pick $r ($dash + 1) [:len $r]]]
        :if ([:typeof $a] != "time") do={ :return "?" }
        :if ([:typeof $b] != "time") do={ :return "?" }
        :return (([:tonum $a] / 60) . "-" . ([:tonum $b] / 60))
    }
    :local kidAll ""
    :foreach kid in=[/ip/kid-control find where name~"hook:"] do={
        :local rec [/ip/kid-control get $kid]
        :local kname [:tostr ($rec->"name")]
        :local kpos [:find $kname "hook:"]
        :local kstart ($kpos + 5)
        :local kend [:find $kname " " $kstart]
        :if ([:typeof $kend] != "num") do={ :set kend [:len $kname] }
        :local kparam [:pick $kname $kstart $kend]
        :if ($kparam ~ "^[A-Za-z0-9_.-]+\$") do={
            :local kflags ""
            :if ([:tostr ($rec->"disabled")] = "true") do={ :set kflags ($kflags . "d") }
            :if ([:tostr ($rec->"paused")] = "true") do={ :set kflags ($kflags . "p") }
            :local kline "$kparam/$kflags"
            :foreach kday in={"mon";"tue";"wed";"thu";"fri";"sat";"sun"} do={
                :local kmain [$rangeMin v=($rec->$kday)]
                :local ktur [$rangeMin v=($rec->("tur-" . $kday))]
                :local kval $kmain
                :if ([:len $ktur] > 0) do={
                    :if ([:len $kval] > 0) do={ :set kval ($kval . "+") }
                    :set kval ($kval . $ktur)
                }
                :set kline ($kline . "/" . $kval)
            }
            # size cap: keep the header short, leave further users out
            :if (([:len $kidAll] + [:len $kline]) < 600) do={
                :if ([:len $kidAll] > 0) do={ :set kidAll ($kidAll . ";") }
                :set kidAll ($kidAll . $kline)
            } else={
                :log warning "remote-hook: kid schedule for $kparam not reported (size cap)"
            }
        } else={
            :log warning "remote-hook: kid-control user name unsafe for headers, skipped"
        }
    }
    :if ([:len $kidAll] = 0) do={ :set kidAll "-" }
    :if ([:typeof [:find $kidAll ","]] != "num") do={
        :if ([:typeof [:find $kidAll ":"]] != "num") do={
            :set kidHdr ",X-Kid-Schedule: $kidAll"
        }
    }
} on-error={
    :log warning "remote-hook: kid-control schedule report failed"
}

# X-Router-Clock: the router's local date and time as "<date>/<H>/<M>" so the
# UI computes "today"/"now" for the schedule in the router's timezone. The
# date is sent as RouterOS prints it ("2026-12-15", older "dec/15/2026");
# the server derives the weekday. No colons: hours and minutes are split
# out of the time string. Any failure only drops the header.
:local clockHdr ""
:do {
    :local cdate [:tostr [/system/clock get date]]
    :local ctime [:tostr [/system/clock get time]]
    :local c1 [:find $ctime ":"]
    :if ([:typeof $c1] = "num") do={
        :local chour [:pick $ctime 0 $c1]
        :local cmin [:pick $ctime ($c1 + 1) ($c1 + 3)]
        :local cval "$cdate/$chour/$cmin"
        :if ($cval ~ "^[A-Za-z0-9/-]+\$") do={
            :set clockHdr ",X-Router-Clock: $cval"
        }
    }
} on-error={}

:do {
    :if ($token != "") do={
        :set content ([/tool/fetch url=$url http-header-field="Authorization: Bearer $token,X-Script-Version: $scriptVersion$seenHdr$kidHdr$clockHdr" output=user as-value duration=10]->"data")
    } else={
        :set content ([/tool/fetch url=$url http-header-field="X-Script-Version: $scriptVersion$seenHdr$kidHdr$clockHdr" output=user as-value duration=10]->"data")
    }
} on-error={
    :log warning "remote-hook: failed to fetch state from $url"
    :error "fetch failed"
}

# Validate response contains expected JSON
:if ([:len $content] = 0) do={
    :log warning "remote-hook: empty response from server"
    :error "empty response"
}
:if ([:typeof [:find $content "\"params\""]] != "num") do={
    :log warning "remote-hook: invalid response (no params key)"
    :error "invalid response"
}

# --- Reentrancy lock: skip if a previous run is still applying changes ---
# With short scheduler intervals a slow conntrack sweep can outlive the
# interval and two runs race on the same rules/connections. Lock is the
# uptime of acquisition; a crashed run's stale lock expires after 90s
# (globals are also wiped on reboot, so no stale lock can survive one).
# Checked after fetch/validation so a dead server never holds the lock.
# The skip is a quiet exit (guard flag, no :error) so the scheduler does
# not log it as a script failure.
:global remoteHookLock
:local nowUptime [/system/resource get uptime]
:local lockBusy false
:if ([:typeof $remoteHookLock] = "time") do={
    :if (($nowUptime - $remoteHookLock) < 1m30s) do={ :set lockBusy true }
}
:if ($lockBusy) do={
    :log info "remote-hook: previous run still active, skipping"
} else={
    :set remoteHookLock $nowUptime
}

# --- Helper: look up param enabled state in JSON ---
# Returns true/false/nil (nil = param not found)
:local lookupEnabled do={
    :local searchStr ("\"$paramName\"")
    :local paramPos [:find $content $searchStr]
    :if ([:typeof $paramPos] != "num") do={ :return nothing }
    :local enabledPos [:find $content "\"enabled\"" $paramPos]
    :if ([:typeof $enabledPos] != "num") do={ :return nothing }
    :local truePos [:find $content "true" $enabledPos]
    :local falsePos [:find $content "false" $enabledPos]
    :if ([:typeof $truePos] = "num" && [:typeof $falsePos] = "num") do={
        :if ($truePos < $falsePos) do={ :return true }
        :return false
    }
    :if ([:typeof $truePos] = "num") do={ :return true }
    :return false
}

# --- Helper: find conntrack entries where src/dst matches addr ---
# field: "src" or "dst". Plain IPs match exactly; CIDRs match by a regex
# prefix of the full octets covered by the mask, dots escaped
# ("172.16.0.0/16" -> "^172\.16\."). Non-octet-aligned masks round down to
# the nearest octet (slight over-match, acceptable for connection clearing).
:local findConns do={
    :local out [:toarray ""]
    :if ([:len $addr] = 0) do={ :return $out }
    :local slashPos [:find $addr "/"]
    :if ([:typeof $slashPos] != "num") do={
        :if ($field = "src") do={
            :do { :set out [/ip/firewall/connection find src-address=$addr] } on-error={}
        } else={
            :do { :set out [/ip/firewall/connection find dst-address=$addr] } on-error={}
        }
        :return $out
    }
    :local net [:pick $addr 0 $slashPos]
    :local mask [:tonum [:pick $addr ($slashPos + 1) [:len $addr]]]
    :local octets ($mask / 8)
    :if ($octets < 1) do={ :set octets 1 }
    :if ($octets > 4) do={ :set octets 4 }
    :local rx "^"
    :local rest $net
    :local i 0
    :while ($i < $octets) do={
        :local dotPos [:find $rest "."]
        :local part $rest
        :if ([:typeof $dotPos] = "num") do={
            :set part [:pick $rest 0 $dotPos]
            :set rest [:pick $rest ($dotPos + 1) [:len $rest]]
        }
        :if ($i > 0) do={ :set rx ($rx . "\\.") }
        :set rx ($rx . $part)
        :set i ($i + 1)
    }
    :if ($octets < 4) do={
        :set rx ($rx . "\\.")
    } else={
        # full IP: stop before the port (or end of string for ICMP)
        :set rx ($rx . "(:|\$)")
    }
    :if ($field = "src") do={
        :do { :set out [/ip/firewall/connection find src-address~"$rx"] } on-error={}
    } else={
        :do { :set out [/ip/firewall/connection find dst-address~"$rx"] } on-error={}
    }
    :return $out
}

# --- Helper: remove conntrack entries matching an address-list ---
# field: "src" or "dst". Returns the number of removed connections.
# Dynamic (FQDN-resolved) list entries can expire mid-loop — the get is
# guarded so a vanished entry is skipped instead of killing the script.
:local clearListConns do={
    :local total 0
    :local addrIds [:toarray ""]
    :do { :set addrIds [/ip/firewall/address-list find where list=$list && !disabled] } on-error={}
    :foreach addrId in=$addrIds do={
        :local addr ""
        :do { :set addr [:tostr [/ip/firewall/address-list get $addrId address]] } on-error={}
        :if ([:len $addr] > 0) do={
            :local connIds [$findConns addr=$addr field=$field]
            :if ([:len $connIds] > 0) do={
                :do { /ip/firewall/connection remove $connIds } on-error={}
                :set total ($total + [:len $connIds])
            }
        }
    }
    :return $total
}

# --- Helper: append item to array unless already present ---
:local appendUnique do={
    :foreach a in=$arr do={
        :if ($a = $item) do={ :return $arr }
    }
    :return ($arr , $item)
}

# --- Helper: apply enable/disable to a rule ---
:local applyRule do={
    :local currentDisabled
    :do {
        :set currentDisabled [[:parse ":return [$section get $ruleId disabled]"]]
    } on-error={}
    :if ($shouldEnable = true) do={
        :if ($currentDisabled = true) do={
            # Pre-collect src IPs for temp-block BEFORE enabling the rule
            :local srcList ""
            :local srcAddr ""
            :local dstList ""
            :local preCollectedSrc [:toarray ""]
            :local hasSrcList false
            :local hasSrcAddr false
            :local hasDstList false
            :if ([:find $section "firewall"] != nothing) do={
                :do { :set srcList [[:parse ":return [$section get $ruleId src-address-list]"]] } on-error={}
                :do { :set srcAddr [[:parse ":return [$section get $ruleId src-address]"]] } on-error={}
                :do { :set dstList [[:parse ":return [$section get $ruleId dst-address-list]"]] } on-error={}
                :set hasSrcList ([:typeof $srcList] = "str" && [:len $srcList] > 0)
                :set hasSrcAddr ([:typeof $srcAddr] = "str" && [:len $srcAddr] > 0)
                :set hasDstList ([:typeof $dstList] = "str" && [:len $dstList] > 0)

                # Priority 1: src-address-list → resolve to IPs
                :if ($hasSrcList) do={
                    :local srcAddrIds [:toarray ""]
                    :do { :set srcAddrIds [/ip/firewall/address-list find where list=$srcList && !disabled] } on-error={}
                    :foreach addrId in=$srcAddrIds do={
                        :local addr ""
                        :do { :set addr [:tostr [/ip/firewall/address-list get $addrId address]] } on-error={}
                        :local slashPos [:find $addr "/"]
                        :if ([:typeof $slashPos] = "num") do={ :set addr [:pick $addr 0 $slashPos] }
                        :if ([:len $addr] > 0) do={
                            :set preCollectedSrc [$appendUnique arr=$preCollectedSrc item=$addr]
                        }
                    }
                }
                # Priority 2: src-address → use directly
                :if ($hasSrcAddr && !$hasSrcList) do={
                    :local addr $srcAddr
                    :local slashPos [:find $addr "/"]
                    :if ([:typeof $slashPos] = "num") do={ :set addr [:pick $addr 0 $slashPos] }
                    :set preCollectedSrc ($preCollectedSrc , $addr)
                }
                # Priority 3: no src info → scan conntrack by dst-address-list
                :if (!$hasSrcList && !$hasSrcAddr && $hasDstList) do={
                    :local dstAddrIds [:toarray ""]
                    :do { :set dstAddrIds [/ip/firewall/address-list find where list=$dstList && !disabled] } on-error={}
                    :foreach addrId in=$dstAddrIds do={
                        :local addr ""
                        :do { :set addr [:tostr [/ip/firewall/address-list get $addrId address]] } on-error={}
                        :foreach connId in=[$findConns addr=$addr field="dst"] do={
                            :do {
                                :local srcIp [:tostr [/ip/firewall/connection get $connId src-address]]
                                # conntrack address may carry ":port" — keep the IP only
                                :local colonPos [:find $srcIp ":"]
                                :if ([:typeof $colonPos] = "num") do={ :set srcIp [:pick $srcIp 0 $colonPos] }
                                :if ([:len $srcIp] > 0) do={
                                    :set preCollectedSrc [$appendUnique arr=$preCollectedSrc item=$srcIp]
                                }
                            } on-error={}
                        }
                    }
                }
            }

            # Enable the rule
            :local enableOk false
            :do {
                [[:parse "$section set $ruleId disabled=no"]]
                :set enableOk true
                :log info "remote-hook: enabled $paramName in $section"
            } on-error={
                :log warning "remote-hook: failed to enable $paramName in $section"
            }

            :if ($enableOk && [:find $section "dns"] != nothing) do={
                :global remoteHookDnsFlushNeeded
                :set remoteHookDnsFlushNeeded true
            }

            # Clear connection tracking only if rule was successfully enabled
            :if ($enableOk && [:find $section "firewall"] != nothing) do={
                :local totalCleared 0

                # Kill existing connections matching the rule's address-lists
                :if ($hasSrcList) do={
                    :set totalCleared ($totalCleared + [$clearListConns list=$srcList field="src" findConns=$findConns])
                }
                :if ($hasDstList) do={
                    :set totalCleared ($totalCleared + [$clearListConns list=$dstList field="dst" findConns=$findConns])
                }

                # Temp-block pre-collected src IPs for 30s, then kill all their connections
                # Check if we have real IPs (not just empty initial element)
                :local hasRealSrc false
                :foreach chk in=$preCollectedSrc do={
                    :if ([:len $chk] > 0) do={ :set hasRealSrc true }
                }
                :if ($hasRealSrc) do={
                    # Ensure drop rule exists before established/related accept
                    :local tbRule [/ip/firewall/filter find comment="hook:_temp-block"]
                    :local estRule [/ip/firewall/filter find where chain=forward connection-state~"established"]
                    :if ([:len $tbRule] = 0) do={
                        :do {
                            :if ([:len $estRule] > 0) do={
                                /ip/firewall/filter add chain=forward src-address-list=_temp-block action=drop comment="hook:_temp-block" place-before=($estRule->0)
                            } else={
                                /ip/firewall/filter add chain=forward src-address-list=_temp-block action=drop comment="hook:_temp-block" place-before=0
                            }
                            :log info "remote-hook: created _temp-block drop rule"
                        } on-error={
                            :log warning "remote-hook: failed to create _temp-block drop rule"
                        }
                    } else={
                        :if ([:len $estRule] > 0) do={
                            :do { /ip/firewall/filter move ($tbRule->0) ($estRule->0) } on-error={}
                        }
                    }
                    :foreach srcIp in=$preCollectedSrc do={
                        :if ([:len $srcIp] > 0) do={
                            :do {
                                /ip/firewall/address-list add list=_temp-block address=$srcIp timeout=30s
                                :log info "remote-hook: temp-blocked $srcIp for 30s ($paramName)"
                            } on-error={}
                            :local allConns [$findConns addr=$srcIp field="src"]
                            :if ([:len $allConns] > 0) do={
                                :do { /ip/firewall/connection remove $allConns } on-error={}
                                :set totalCleared ($totalCleared + [:len $allConns])
                            }
                        }
                    }
                }

                :if ($totalCleared > 0) do={
                    :log info "remote-hook: cleared $totalCleared connections for $paramName"
                }
            }
        }
    } else={
        :if ($currentDisabled = false) do={
            :local disableOk false
            :do {
                [[:parse "$section set $ruleId disabled=yes"]]
                :set disableOk true
                :log info "remote-hook: disabled $paramName in $section"
            } on-error={
                :log warning "remote-hook: failed to disable $paramName in $section"
            }
            :if ($disableOk && [:find $section "dns"] != nothing) do={
                :global remoteHookDnsFlushNeeded
                :set remoteHookDnsFlushNeeded true
            }
        }
    }
}

# --- Sections to scan ---
# Normal logic:   enabled=true in web → disabled=no on MikroTik (rule active)
# Inverted logic: enabled=true in web → disabled=yes on MikroTik (rule inactive)
:local sections {
    "/ip/firewall/filter";
    "/ip/firewall/nat";
    "/ip/firewall/mangle";
    "/ip/kid-control";
    "/ip/dns/static"
}

# Sections with inverted logic (kid-control: disabling rule = removing restrictions)
:local invertedSections {
    "/ip/kid-control"
}

# --- Helper: check if section has inverted logic ---
:local isInverted do={
    :foreach s in=$invertedSections do={
        :if ($s = $section) do={ :return true }
    }
    :return false
}

# --- Helper: process found rules ---
:local processRules do={
    :foreach ruleId in=$rules do={
        :local tagValue
        :do {
            :set tagValue [[:parse ":return [$section get $ruleId $field]"]]
        } on-error={}

        :if ([:typeof $tagValue] = "str") do={
            :local hookPos [:find $tagValue "hook:"]
            :if ([:typeof $hookPos] = "num") do={
                :local paramStart ($hookPos + 5)
                :local paramEnd [:find $tagValue " " $paramStart]
                :local paramName
                :if ([:typeof $paramEnd] = "num") do={
                    :set paramName [:pick $tagValue $paramStart $paramEnd]
                } else={
                    :set paramName [:pick $tagValue $paramStart [:len $tagValue]]
                }
                # Inventory for X-Seen-Params (reported next run)
                :global remoteHookSeenNew
                :set remoteHookSeenNew [$appendUnique arr=$remoteHookSeenNew item=$paramName]
                :local shouldEnable [$lookupEnabled paramName=$paramName content=$content]
                :if ([:typeof $shouldEnable] = "bool") do={
                    # Invert logic for kid-control sections
                    :if ($inverted = true) do={
                        :if ($shouldEnable = true) do={
                            :set shouldEnable false
                        } else={
                            :set shouldEnable true
                        }
                    }
                    # Contain failures to this one rule: the rest of the
                    # rules, dns toggles and lock release must still run
                    :do {
                        [$applyRule section=$section ruleId=$ruleId paramName=$paramName shouldEnable=$shouldEnable findConns=$findConns clearListConns=$clearListConns appendUnique=$appendUnique]
                    } on-error={
                        :log warning "remote-hook: apply error for $paramName in $section"
                    }
                }
            }
        }
    }
}

# --- Main: scan sections, flush DNS, auto-import, auto-update (skipped when locked) ---
:if (!$lockBusy) do={
    :global remoteHookSeenNew
    :set remoteHookSeenNew [:toarray ""]

    # --- Scan each section ---
    :foreach section in=$sections do={
        :local inverted [$isInverted section=$section invertedSections=$invertedSections]

        # --- 1. Search by comment field (firewall rules etc.) ---
        :local rulesByComment
        :do {
            :set rulesByComment [[:parse ":return [$section find where comment~\"hook:\"]"]]
        } on-error={}
        :if ([:typeof $rulesByComment] = "array") do={
            [$processRules rules=$rulesByComment section=$section field="comment" inverted=$inverted lookupEnabled=$lookupEnabled applyRule=$applyRule findConns=$findConns clearListConns=$clearListConns appendUnique=$appendUnique content=$content]
        }

        # --- 2. Search by name field (kid-control etc.) ---
        :local rulesByName
        :do {
            :set rulesByName [[:parse ":return [$section find where name~\"hook:\"]"]]
        } on-error={}
        :if ([:typeof $rulesByName] = "array") do={
            [$processRules rules=$rulesByName section=$section field="name" inverted=$inverted lookupEnabled=$lookupEnabled applyRule=$applyRule findConns=$findConns clearListConns=$clearListConns appendUnique=$appendUnique content=$content]
        }
    }

    # --- Flush DNS cache once if any /ip/dns/static entry changed ---
    :if ($remoteHookDnsFlushNeeded = true) do={
        :do {
            /ip/dns/cache/flush
            :log info "remote-hook: flushed DNS cache after dns/static toggle"
        } on-error={
            :log warning "remote-hook: failed to flush DNS cache"
        }
    }

    # --- Sync kids-devices address-list from kid-control ---
    # Kids are kid-control users named "hook:*"; their devices are bound by
    # MAC, IPs come from DHCP leases (incl. reservations of offline devices).
    # Synced entries carry comment "kc:auto"; manual entries are never touched.
    # Guarded: an error here must not skip seen-publish, template import,
    # auto-update and the lock release below.
    :do {
        :local kidsDesired [:toarray ""]
        :foreach kdev in=[/ip/kid-control/device find where user~"hook:"] do={
            :local kmac ""
            :do { :set kmac [:tostr [/ip/kid-control/device get $kdev mac-address]] } on-error={}
            :if ([:len $kmac] > 0) do={
                :foreach klease in=[/ip/dhcp-server/lease find where mac-address=$kmac] do={
                    :local kip ""
                    :do { :set kip [:tostr [/ip/dhcp-server/lease get $klease address]] } on-error={}
                    :if ([:len $kip] > 0) do={
                        :set kidsDesired [$appendUnique arr=$kidsDesired item=$kip]
                    }
                }
            }
        }
        :foreach kentry in=[/ip/firewall/address-list find where list="kids-devices" && comment="kc:auto"] do={
            :local kaddr ""
            :do { :set kaddr [:tostr [/ip/firewall/address-list get $kentry address]] } on-error={}
            :local kkeep false
            :foreach kd in=$kidsDesired do={
                :if ($kd = $kaddr) do={ :set kkeep true }
            }
            :if (!$kkeep) do={
                :do {
                    /ip/firewall/address-list remove $kentry
                    :log info "remote-hook: kids-devices removed stale $kaddr"
                } on-error={}
            }
        }
        :foreach kd in=$kidsDesired do={
            :if ([:len $kd] > 0) do={
                :if ([:len [/ip/firewall/address-list find where list="kids-devices" && address=$kd]] = 0) do={
                    :do {
                        /ip/firewall/address-list add list=kids-devices address=$kd comment="kc:auto"
                        :log info "remote-hook: kids-devices added $kd"
                    } on-error={}
                }
            }
        }
    } on-error={
        :log warning "remote-hook: kids-devices sync failed"
    }

    # --- Publish rule inventory for the next run's X-Seen-Params header ---
    # ";"-joined: a comma would split the header value into bogus headers
    # Only header-safe tags (a bad one would drop the whole header).
    :local seenJoined ""
    :foreach s in=$remoteHookSeenNew do={
        :if ([:tostr $s] ~ "^[A-Za-z0-9_.-]+\$") do={
            :if ([:len $seenJoined] > 0) do={ :set seenJoined ($seenJoined . ";") }
            :set seenJoined ($seenJoined . $s)
        }
    }
    :set remoteHookSeen $seenJoined

    # --- Auto-import service templates when their content changes ---
    # Server sends templates_hash over the templates imported in the app.
    # Import runs only on mismatch (new service imported / catalog updated);
    # the generated script is idempotent, existing entries are kept.
    :local tplHash ""
    :local tplPos [:find $content "\"templates_hash\""]
    :if ([:typeof $tplPos] = "num") do={
        :local q1 [:find $content "\"" ($tplPos + 16)]
        :if ([:typeof $q1] = "num") do={
            :local q2 [:find $content "\"" ($q1 + 1)]
            :if ([:typeof $q2] = "num") do={
                :set tplHash [:pick $content ($q1 + 1) $q2]
            }
        }
    }
    # A failed import of the same hash is retried at most every 5 min
    # (each attempt writes the file to flash).
    :global remoteHookTplHash
    :global remoteHookTplFailHash
    :global remoteHookTplFailAt
    :local curTplHash ""
    :if ([:typeof $remoteHookTplHash] = "str") do={ :set curTplHash $remoteHookTplHash }
    :local tplRetryOk true
    :if ([:typeof $remoteHookTplFailHash] = "str") do={
        :if ($remoteHookTplFailHash = $tplHash) do={
            :if ([:typeof $remoteHookTplFailAt] = "time") do={
                :if (($nowUptime - $remoteHookTplFailAt) < 5m) do={ :set tplRetryOk false }
            }
        }
    }
    :if ([:len $tplHash] > 0 && $tplHash != $curTplHash && $tplRetryOk) do={
        :log info "remote-hook: templates changed, importing"
        :local tplBaseUrl [:pick $url 0 [:find $url "/api/state"]]
        :do {
            /tool/fetch url="$tplBaseUrl/mikrotik/templates.rsc?imported=1" dst-path=remote-hook-templates.rsc duration=15
            /import file-name=remote-hook-templates.rsc
            :set remoteHookTplHash $tplHash
            :set remoteHookTplFailHash
            :log info "remote-hook: templates imported ($tplHash)"
        } on-error={
            :set remoteHookTplFailHash $tplHash
            :set remoteHookTplFailAt $nowUptime
            :log warning "remote-hook: template import failed (retry in 5m)"
        }
        :do { /file/remove remote-hook-templates.rsc } on-error={}
    }

    # --- Auto-update script if server signals new version ---
    :local updatePos [:find $content "\"script_update\""]
    :if ([:typeof $updatePos] = "num") do={
        :local trueCheck [:find $content "true" $updatePos]
        :if ([:typeof $trueCheck] != "num") do={ :set updatePos nothing }
    }
    :if ([:typeof $updatePos] = "num") do={
        :log info "remote-hook: server signals script update, downloading new version"
        # Derive base URL from api/state URL
        :local baseUrl [:pick $url 0 [:find $url "/api/state"]]
        :local rscUrl "$baseUrl/mikrotik/remote-hook.rsc"
        :local newScript ""
        :do {
            :if ($token != "") do={
                :set newScript ([/tool/fetch url=$rscUrl http-header-field="Authorization: Bearer $token" output=user as-value duration=10]->"data")
            } else={
                :set newScript ([/tool/fetch url=$rscUrl output=user as-value duration=10]->"data")
            }
        } on-error={
            :log warning "remote-hook: failed to download updated script"
        }
        # Apply only a complete download: a truncated script would replace
        # this one with unparseable source and kill the whole sync loop.
        # Also refuse a copy whose url placeholder was never substituted
        # (server container started without HOST_IP) — it could never
        # fetch again. Literals are concatenated so neither this line nor
        # entrypoint.sh's sed matches them.
        :local eofMarker ("# remote-hook " . "EOF")
        :if ([:typeof [:find $newScript ("your" . "-server")]] = "num") do={
            :log warning "remote-hook: downloaded script has no server address (HOST_IP unset on server?), not applying"
            :set newScript ""
        }
        :if ([:typeof [:find $newScript $eofMarker]] = "num") do={
            :do {
                /system/script set $scriptName source=$newScript
                :log info "remote-hook: script updated successfully"
            } on-error={
                :log warning "remote-hook: failed to update script source"
            }
        } else={
            :if ([:len $newScript] > 0) do={
                :log warning "remote-hook: downloaded script has no EOF marker (truncated?), not applying"
            }
        }
    }

    # Release the reentrancy lock (a crashed run's lock expires by itself)
    :set remoteHookLock

    :log info "remote-hook: sync completed"
}

# remote-hook EOF
