local mp = require 'mp'
local assdraw = require 'mp.assdraw'

local visible = true
local show_signal = false
local hide_timer = nil
local signal_text = ""
local ov = mp.create_osd_overlay("ass-events")

local buttons_live = {
    { label = "CH -",   action = "prev" },
    { label = "CH +",   action = "next" },
    { label = "Signal", action = "signal" },
    { label = "CC",     action = "cc" },
    { label = "Pause",  action = "pause" },
    { label = "Guide",  action = "stop" },
}

local buttons_vod = {
    { label = "<< 30s", action = "seek_back_30" },
    { label = "< 10s",  action = "seek_back_10" },
    { label = "CC",     action = "cc" },
    { label = "Pause",  action = "pause" },
    { label = "10s >",  action = "seek_fwd_10" },
    { label = "30s >>", action = "seek_fwd_30" },
    { label = "Guide",  action = "stop" },
}

local function cc_active()
    local vis = mp.get_property_bool("sub-visibility", false)
    local sid = mp.get_property("sid", "no")
    return vis and sid ~= "no" and sid ~= "false" and sid ~= ""
end

local function toggle_cc()
    if cc_active() then
        mp.set_property_bool("sub-visibility", false)
        mp.osd_message("CC / Subtitles: Off", 1.5)
        return
    end
    local sid = mp.get_property("sid", "no")
    if sid == "no" or sid == "false" or sid == "" then
        local count = mp.get_property_number("track-list/count", 0) or 0
        local first_sub = nil
        local eng_sub = nil
        for i = 0, count - 1 do
            if mp.get_property(string.format("track-list/%d/type", i)) == "sub" then
                local id = mp.get_property_number(string.format("track-list/%d/id", i), 1)
                local lang = (mp.get_property(string.format("track-list/%d/lang", i), "") or ""):lower()
                if not first_sub then first_sub = id end
                if lang == "en" or lang == "eng" or lang == "english" then
                    eng_sub = id
                    break
                end
            end
        end
        local chosen = eng_sub or first_sub
        if chosen then
            mp.set_property("sid", tostring(chosen))
        else
            mp.set_property("sid", "auto")
        end
    end
    mp.set_property_bool("sub-visibility", true)
    local lang = mp.get_property("current-tracks/sub/lang", "") or ""
    local title = mp.get_property("current-tracks/sub/title", "") or ""
    local info = (lang ~= "" and lang) or title
    if info ~= "" then
        mp.osd_message("CC / Subtitles: On (" .. info .. ")", 1.5)
    else
        mp.osd_message("CC / Subtitles: On", 1.5)
    end
end

local function is_live_stream()
    local path = mp.get_property("path", "") or ""
    if path:find(":9981/", 1, true) or path:find("%.m3u8") or path:find(":34400/", 1, true) then
        return true
    end
    local dur = mp.get_property_number("duration", 0) or 0
    return dur <= 0
end

local function active_buttons()
    if is_live_stream() then
        return buttons_live
    end
    return buttons_vod
end

local function fmt_time(sec)
    if not sec or sec < 0 then sec = 0 end
    local s = math.floor(sec + 0.5)
    local h = math.floor(s / 3600)
    local m = math.floor((s % 3600) / 60)
    local rem = s % 60
    if h > 0 then
        return string.format("%d:%02d:%02d", h, m, rem)
    end
    return string.format("%d:%02d", m, rem)
end

local function post_api(path)
    mp.command_native_async({
        name = "subprocess",
        playback_only = false,
        args = { "curl", "-s", "-X", "POST", "http://127.0.0.1:8097" .. path }
    }, function() end)
end

local function fetch_signal()
    if not show_signal then return end
    local vbr = mp.get_property_number("video-bitrate", 0) or 0
    local fps = mp.get_property_number("estimated-vf-fps", 0) or 0
    local drop = mp.get_property_number("frame-drop-count", 0) or 0
    mp.command_native_async({
        name = "subprocess",
        playback_only = false,
        capture_stdout = true,
        args = { "curl", "-s", "--max-time", "1", "http://127.0.0.1:8097/api/signal" }
    }, function(ok, res)
        local extra = ""
        if ok and res and res.stdout and #res.stdout > 2 then
            local sig = res.stdout:match('"signal_pct":([%d%.]+)')
            local snr = res.stdout:match('"snr_db":([%d%.]+)')
            if sig then extra = string.format("Signal: %s%%  SNR: %s dB  |  ", sig, snr or "?") end
        end
        signal_text = string.format("%s%.1f Mbps  %.1f fps  drops: %d", extra, vbr / 1000000, fps, drop)
        render()
    end)
end

function render()
    local w, h = mp.get_osd_size()
    if not w or w == 0 then return end
    ov.res_x = w
    ov.res_y = h
    local lines = {}

    if show_signal and signal_text ~= "" then
        table.insert(lines, string.format(
            "{\\an7\\pos(18,18)\\fs22\\b1\\c&H86EFAC&\\bord2\\shad1\\3c&H000000&}%s",
            signal_text
        ))
    end

    if visible then
        local bar_h = 74
        local y0 = h - bar_h - 14
        local margin = 16
        local gap = 12
        local live = is_live_stream()
        local btns = active_buttons()
        local paused = mp.get_property_bool("pause", false)

        if not live then
            local dur = mp.get_property_number("duration", 0) or 0
            local pos = mp.get_property_number("time-pos", 0) or 0
            if dur > 0 then
                local seek_h = 30
                local seek_y0 = y0 - seek_h - 12
                local track_w = w - margin * 2
                local pct = math.max(0, math.min(1, pos / dur))
                local fill_w = math.max(12, math.floor(track_w * pct))

                local track_ass = assdraw.ass_new()
                track_ass:draw_start()
                track_ass:round_rect_cw(margin, seek_y0, margin + track_w, seek_y0 + seek_h, 8)
                track_ass:draw_stop()
                table.insert(lines, string.format(
                    "{\\an7\\pos(0,0)\\p1\\1c&H28241C&\\1a&H30&\\bord2\\3c&H52525B&}%s",
                    track_ass.text
                ))

                local fill_ass = assdraw.ass_new()
                fill_ass:draw_start()
                fill_ass:round_rect_cw(margin, seek_y0, margin + fill_w, seek_y0 + seek_h, 8)
                fill_ass:draw_stop()
                table.insert(lines, string.format(
                    "{\\an7\\pos(0,0)\\p1\\1c&H367C2B&\\1a&H18&\\bord0}%s",
                    fill_ass.text
                ))

                table.insert(lines, string.format(
                    "{\\an5\\pos(%d,%d)\\fs20\\b1\\c&HFFFFFF&\\bord1\\3c&H000000&}%s / %s",
                    math.floor(w / 2), seek_y0 + math.floor(seek_h / 2),
                    fmt_time(pos), fmt_time(dur)
                ))
            end
        end

        local btn_w = math.floor((w - margin * 2 - gap * (#btns - 1)) / #btns)

        for i, b in ipairs(btns) do
            local x0 = margin + (i - 1) * (btn_w + gap)
            local bg = "28241C"
            if b.action == "stop" then bg = "2626DC" end
            if b.action == "signal" and show_signal then bg = "367C2B" end
            if b.action == "cc" and cc_active() then bg = "367C2B" end
            local label = b.label
            if b.action == "pause" and paused then label = "Play" end
            local ass = assdraw.ass_new()
            ass:draw_start()
            ass:round_rect_cw(x0, y0, x0 + btn_w, y0 + bar_h, 10)
            ass:draw_stop()
            table.insert(lines, string.format(
                "{\\an7\\pos(0,0)\\p1\\1c&H%s&\\1a&H28&\\bord2\\3c&H52525B&}%s",
                bg, ass.text
            ))
            table.insert(lines, string.format(
                "{\\an5\\pos(%d,%d)\\fs24\\b1\\c&HFFFFFF&\\bord0}%s",
                x0 + math.floor(btn_w / 2), y0 + math.floor(bar_h / 2), label
            ))
        end
    end

    ov.data = table.concat(lines, "\n")
    ov:update()
end

local function reset_hide()
    if hide_timer then hide_timer:kill() end
    hide_timer = mp.add_timeout(5, function()
        visible = false
        render()
    end)
end

mp.add_forced_key_binding("MBTN_LEFT", "porthole-touch", function()
    local mx, my = mp.get_mouse_pos()
    local w, h = mp.get_osd_size()
    local bar_h = 74
    local y0 = h - bar_h - 14
    local margin = 16

    if visible and not is_live_stream() then
        local dur = mp.get_property_number("duration", 0) or 0
        local seek_h = 30
        local seek_y0 = y0 - seek_h - 12
        if dur > 0 and my >= seek_y0 - 8 and my <= seek_y0 + seek_h + 8 and mx >= margin and mx <= w - margin then
            local pct = math.max(0, math.min(1, (mx - margin) / (w - margin * 2)))
            mp.commandv("seek", pct * 100, "absolute-percent")
            reset_hide()
            render()
            return
        end
    end

    if visible and my >= y0 and my <= y0 + bar_h then
        local gap = 12
        local btns = active_buttons()
        local btn_w = math.floor((w - margin * 2 - gap * (#btns - 1)) / #btns)
        for i, b in ipairs(btns) do
            local x0 = margin + (i - 1) * (btn_w + gap)
            if mx >= x0 and mx <= x0 + btn_w then
                if b.action == "prev" then
                    post_api("/api/channel/prev")
                elseif b.action == "next" then
                    post_api("/api/channel/next")
                elseif b.action == "seek_back_30" then
                    mp.commandv("seek", -30, "relative")
                elseif b.action == "seek_back_10" then
                    mp.commandv("seek", -10, "relative")
                elseif b.action == "seek_fwd_10" then
                    mp.commandv("seek", 10, "relative")
                elseif b.action == "seek_fwd_30" then
                    mp.commandv("seek", 30, "relative")
                elseif b.action == "signal" then
                    show_signal = not show_signal
                    if show_signal then fetch_signal() else render() end
                elseif b.action == "cc" then
                    toggle_cc()
                elseif b.action == "pause" then
                    mp.command("cycle pause")
                elseif b.action == "stop" then
                    post_api("/api/control/stop")
                    mp.command("quit")
                end
                reset_hide()
                render()
                return
            end
        end
    end

    visible = not visible
    render()
    if visible then reset_hide() end
end)

mp.add_periodic_timer(2, fetch_signal)
mp.observe_property("osd-width", "number", render)
mp.observe_property("osd-height", "number", render)
mp.observe_property("duration", "number", render)
mp.observe_property("pause", "bool", render)
mp.observe_property("sub-visibility", "bool", render)
mp.observe_property("sid", "string", render)
mp.observe_property("time-pos", "number", function()
    if visible and not is_live_stream() then
        render()
    end
end)
reset_hide()
render()
