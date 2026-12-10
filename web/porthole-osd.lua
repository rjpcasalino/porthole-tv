local mp = require 'mp'
local assdraw = require 'mp.assdraw'

local visible = true
local show_signal = false
local hide_timer = nil
local signal_text = ""

local buttons = {
    { label = "CH -",   action = "prev" },
    { label = "CH +",   action = "next" },
    { label = "Signal", action = "signal" },
    { label = "Pause",  action = "pause" },
    { label = "Guide",  action = "stop" },
}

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
    local ov = mp.create_osd_overlay("ass-events")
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
        local btn_w = math.floor((w - margin * 2 - gap * (#buttons - 1)) / #buttons)

        for i, b in ipairs(buttons) do
            local x0 = margin + (i - 1) * (btn_w + gap)
            local bg = "28241C"
            if b.action == "stop" then bg = "2626DC" end
            if b.action == "signal" and show_signal then bg = "367C2B" end
            local ass = assdraw.ass_new()
            ass:draw_start()
            ass:round_rect_cw(x0, y0, x0 + btn_w, y0 + bar_h, 10)
            ass:draw_stop()
            table.insert(lines, string.format(
                "{\\an7\\pos(0,0)\\p1\\1c&H%s&\\1a&H28&\\bord2\\3c&H52525B&}%s",
                bg, ass.text
            ))
            table.insert(lines, string.format(
                "{\\an5\\pos(%d,%d)\\fs26\\b1\\c&HFFFFFF&\\bord0}%s",
                x0 + math.floor(btn_w / 2), y0 + math.floor(bar_h / 2), b.label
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

    if visible and my >= y0 and my <= y0 + bar_h then
        local margin = 16
        local gap = 12
        local btn_w = math.floor((w - margin * 2 - gap * (#buttons - 1)) / #buttons)
        for i, b in ipairs(buttons) do
            local x0 = margin + (i - 1) * (btn_w + gap)
            if mx >= x0 and mx <= x0 + btn_w then
                if b.action == "prev" then
                    post_api("/api/channel/prev")
                elseif b.action == "next" then
                    post_api("/api/channel/next")
                elseif b.action == "signal" then
                    show_signal = not show_signal
                    if show_signal then fetch_signal() else render() end
                elseif b.action == "pause" then
                    mp.command("cycle pause")
                elseif b.action == "stop" then
                    post_api("/api/control/stop")
                    mp.command("quit")
                end
                reset_hide()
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
reset_hide()
render()
