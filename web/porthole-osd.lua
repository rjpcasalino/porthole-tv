local mp = require 'mp'
local assdraw = require 'mp.assdraw'

local visible = true
local show_info = false
local hide_timer = nil
local tuner_line = ""
local rec_active = false
local rec_badge = ""
local ov = mp.create_osd_overlay("ass-events")

local buttons_live = {
    { label = "CH -",  action = "prev" },
    { label = "CH +",  action = "next" },
    { label = "Info",  action = "info" },
    { label = "Rec",   action = "rec" },
    { label = "CC",    action = "cc" },
    { label = "Pause", action = "pause" },
    { label = "Guide", action = "stop" },
}

local buttons_vod = {
    { label = "-30s",  action = "seek_back_30" },
    { label = "-10s",  action = "seek_back_10" },
    { label = "Info",  action = "info" },
    { label = "Rec",   action = "rec" },
    { label = "CC",    action = "cc" },
    { label = "Pause", action = "pause" },
    { label = "+10s",  action = "seek_fwd_10" },
    { label = "+30s",  action = "seek_fwd_30" },
    { label = "Guide", action = "stop" },
}

local function is_live_stream()
    local path = mp.get_property("path", "") or ""
    if path:find(":9981/", 1, true) or path:find("%.m3u8") or path:find(":34400/", 1, true) then
        return true
    end
    local dur = mp.get_property_number("duration", 0) or 0
    return dur <= 0
end

local function is_ota_stream()
    local path = mp.get_property("path", "") or ""
    return path:find(":9981/", 1, true) ~= nil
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

local function post_api(path, cb)
    mp.command_native_async({
        name = "subprocess",
        playback_only = false,
        capture_stdout = true,
        args = { "curl", "-s", "-X", "POST", "http://127.0.0.1:8097" .. path }
    }, function(ok, res)
        if cb then cb(ok, res) end
    end)
end

local function poll_status()
    if not show_info and not rec_active then return end
    mp.command_native_async({
        name = "subprocess",
        playback_only = false,
        capture_stdout = true,
        args = { "curl", "-s", "--max-time", "1", "http://127.0.0.1:8097/api/status" }
    }, function(ok, res)
        if ok and res and res.stdout then
            local s = res.stdout
            local act = s:match('"active":(true|false)')
            rec_active = (act == "true")
            if rec_active then
                local sz = s:match('"human_size":"([^"]+)"') or "0 B"
                local el = tonumber(s:match('"elapsed_sec":(%d+)')) or 0
                rec_badge = string.format("● REC  %s  •  %s", fmt_time(el), sz)
            else
                rec_badge = ""
            end
        end
        render()
    end)

    if show_info and is_ota_stream() then
        mp.command_native_async({
            name = "subprocess",
            playback_only = false,
            capture_stdout = true,
            args = { "curl", "-s", "--max-time", "1", "http://127.0.0.1:8097/api/signal" }
        }, function(ok, res)
            if ok and res and res.stdout and #res.stdout > 2 then
                local sig = res.stdout:match('"signal":"([^"]+)"')
                local snr = res.stdout:match('"snr_db":"([^"]+)"')
                local te = res.stdout:match('"te":(%d+)')
                local cc = res.stdout:match('"cc":(%d+)')
                if sig then
                    tuner_line = string.format("OTA Tuner: %s  |  SNR: %s dB  |  TE: %s  CC: %s", sig, snr or "?", te or "0", cc or "0")
                end
            end
            render()
        end)
    else
        tuner_line = ""
    end
end

local function current_title()
    local title = mp.get_property("title", "") or ""
    if title == "" then
        title = mp.get_property("media-title", "") or ""
    end
    return (title:gsub("^porthole%-tv:%s*", ""))
end

local function trunc(s, maxc)
    if #s <= maxc then return s end
    return s:sub(1, math.max(1, maxc - 3)) .. "..."
end

local function build_info_lines()
    local title = current_title()
    local vcodec = mp.get_property("video-codec", "?") or "?"
    local vw = mp.get_property_number("width", 0) or 0
    local vh = mp.get_property_number("height", 0) or 0
    local fps = mp.get_property_number("estimated-vf-fps", 0) or 0
    local vbr = (mp.get_property_number("video-bitrate", 0) or 0) / 1000000
    local hwdec = mp.get_property("hwdec-current", "no") or "no"
    local drops = mp.get_property_number("frame-drop-count", 0) or 0

    local acodec = mp.get_property("audio-codec-name", "?") or "?"
    local ach = mp.get_property_number("audio-params/channel-count", 0) or 0
    local arate = (mp.get_property_number("audio-params/samplerate", 0) or 0) / 1000
    local abr = (mp.get_property_number("audio-bitrate", 0) or 0) / 1000

    local cdur = mp.get_property_number("demuxer-cache-duration", 0) or 0
    local avsync = (mp.get_property_number("avsync", 0) or 0) * 1000

    local src = is_ota_stream() and "OTA" or (is_live_stream() and "HLS" or "VOD")
    local out = {
        string.format("[%s] %s", src, title),
        string.format("Video: %s %dx%d %.2ffps • %.2fMbps • hw:%s • drops:%d", vcodec, vw, vh, fps, vbr, hwdec, drops),
        string.format("Audio: %s %dch %.1fkHz • %.0fkbps  |  Cache: %.1fs  A-V: %.0fms", acodec, ach, arate, abr, cdur, avsync),
    }
    if tuner_line ~= "" then
        table.insert(out, tuner_line)
    end
    return out
end

function render()
    local w, h = mp.get_osd_size()
    if not w or w == 0 then return end
    ov.res_x = w
    ov.res_y = h
    local lines = {}

    local right_reserve = (rec_active and rec_badge ~= "") and 286 or 16

    -- Top-left Power-User Details HUD (or compact Now Playing title pill when overlay is visible)
    if show_info then
        local info = build_info_lines()
        local bx, by = 16, 16
        local box_w = math.max(320, w - bx - right_reserve)
        local line_h = 22
        local box_h = #info * line_h + 14
        local maxc = math.floor((box_w - 22) / 8.2)
        local ass = assdraw.ass_new()
        ass:draw_start()
        ass:round_rect_cw(bx, by, bx + box_w, by + box_h, 10)
        ass:draw_stop()
        table.insert(lines, string.format(
            "{\\an7\\pos(0,0)\\p1\\1c&H181612&\\1a&H26&\\bord2\\3c&H52525B&}%s",
            ass.text
        ))
        for idx, txt in ipairs(info) do
            local color = (idx == 1) and "86EFAC" or "F4F4F5"
            table.insert(lines, string.format(
                "{\\an7\\pos(%d,%d)\\clip(%d,%d,%d,%d)\\fs16\\b%d\\c&H%s&\\bord1\\3c&H000000&}%s",
                bx + 10, by + 7 + (idx - 1) * line_h,
                bx + 6, by + 4, bx + box_w - 6, by + box_h - 4,
                (idx == 1) and 1 or 0, color, trunc(txt, maxc)
            ))
        end
    elseif visible then
        local title = current_title()
        if title ~= "" then
            local bx, by = 16, 16
            local box_w = math.max(240, w - bx - right_reserve)
            local box_h = 38
            local maxc = math.floor((box_w - 24) / 9.5)
            local ass = assdraw.ass_new()
            ass:draw_start()
            ass:round_rect_cw(bx, by, bx + box_w, by + box_h, 10)
            ass:draw_stop()
            table.insert(lines, string.format(
                "{\\an7\\pos(0,0)\\p1\\1c&H181612&\\1a&H28&\\bord2\\3c&H52525B&}%s",
                ass.text
            ))
            table.insert(lines, string.format(
                "{\\an4\\pos(%d,%d)\\clip(%d,%d,%d,%d)\\fs18\\b1\\c&HFFFFFF&\\bord1\\3c&H000000&}%s",
                bx + 12, by + math.floor(box_h / 2),
                bx + 8, by + 4, bx + box_w - 8, by + box_h - 4,
                trunc(title, maxc)
            ))
        end
    end

    -- Top-right Live Recording Badge (always visible while recording)
    if rec_active and rec_badge ~= "" then
        local bw, bh = 270, 38
        local bx = w - bw - 16
        local by = 16
        local ass = assdraw.ass_new()
        ass:draw_start()
        ass:round_rect_cw(bx, by, bx + bw, by + bh, 10)
        ass:draw_stop()
        table.insert(lines, string.format(
            "{\\an7\\pos(0,0)\\p1\\1c&H1C1C99&\\1a&H18&\\bord2\\3c&H4444EF&}%s",
            ass.text
        ))
        table.insert(lines, string.format(
            "{\\an5\\pos(%d,%d)\\fs20\\b1\\c&HFFFFFF&\\bord0}%s",
            bx + math.floor(bw / 2), by + math.floor(bh / 2), rec_badge
        ))
    end

    if visible then
        local bar_h = 70
        local y0 = h - bar_h - 14
        local margin = 12
        local gap = 8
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
        local btn_fs = math.max(14, math.min(20, math.floor(btn_w / 4.5)))

        for i, b in ipairs(btns) do
            local x0 = margin + (i - 1) * (btn_w + gap)
            local bg = "28241C"
            if b.action == "stop" then bg = "2626DC" end
            if b.action == "info" and show_info then bg = "367C2B" end
            if b.action == "rec" and rec_active then bg = "1C1CDC" end
            if b.action == "cc" and cc_active() then bg = "367C2B" end
            local label = b.label
            if b.action == "pause" and paused then label = "Play" end
            if b.action == "rec" and rec_active then label = "■ Rec" end
            local ass = assdraw.ass_new()
            ass:draw_start()
            ass:round_rect_cw(x0, y0, x0 + btn_w, y0 + bar_h, 10)
            ass:draw_stop()
            table.insert(lines, string.format(
                "{\\an7\\pos(0,0)\\p1\\1c&H%s&\\1a&H28&\\bord2\\3c&H52525B&}%s",
                bg, ass.text
            ))
            table.insert(lines, string.format(
                "{\\an5\\pos(%d,%d)\\clip(%d,%d,%d,%d)\\fs%d\\b1\\c&HFFFFFF&\\bord0}%s",
                x0 + math.floor(btn_w / 2), y0 + math.floor(bar_h / 2),
                x0 + 4, y0 + 4, x0 + btn_w - 4, y0 + bar_h - 4,
                btn_fs, label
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
    local bar_h = 70
    local y0 = h - bar_h - 14
    local margin = 12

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
        local gap = 8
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
                elseif b.action == "info" then
                    show_info = not show_info
                    if show_info then poll_status() else render() end
                elseif b.action == "rec" then
                    post_api("/api/record/toggle", function()
                        rec_active = not rec_active
                        poll_status()
                    end)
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

mp.add_periodic_timer(1, poll_status)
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
