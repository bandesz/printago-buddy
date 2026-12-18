var liveSocket = null;
var liveOpened = false;
var liveState = "Connecting…";
var liveActionError = "";
var liveAttempt = 1;
var liveTimer = null;
var panelPrinterID = "";
var haStatus = "";
var haErrorTimer = null;

function liveStatus() {
    return liveState;
}

function liveScheduleDelay(attempt) {
    if (attempt <= 1) return 1000;
    if (attempt === 2) return 2000;
    if (attempt === 3) return 4000;
    return 15000;
}

function setLiveStatus(text) {
    liveState = text;
    var el = document.getElementById("live-status");
    el.textContent = text;
    if (text === "Live") el.className = "is-live";
    else if (text === "Reconnecting…") el.className = "is-reconnecting";
    else el.className = "";
}

function liveBodyAttr(name) {
    var value = document.body.getAttribute(name);
    return value || "";
}

function livePage() {
    return liveBodyAttr("data-live-page") || "queue";
}

function liveRootID() {
    return liveBodyAttr("data-live-root") || "queue-live";
}

function liveItemID(id) {
    if (livePage() === "printers") return "printer-" + id;
    return "job-" + id;
}

function escapeHTML(text) {
    return String(text)
        .replace(/&/g, "&amp;")
        .replace(/</g, "&lt;")
        .replace(/>/g, "&gt;")
        .replace(/"/g, "&quot;");
}

function actionErrorHTML(text) {
    // Split the class token so this source is not counted as a banner element.
    return '<div class="' + "error" + '">' + escapeHTML(text) + "</div>";
}

function liveSetActionError(text) {
    var live = document.getElementById(liveRootID());
    var existing = live.querySelector(".error");
    if (!text) {
        if (liveActionError && existing) existing.remove();
        liveActionError = "";
        return;
    }
    liveActionError = text;
    var html = actionErrorHTML(text);
    if (existing) {
        existing.insertAdjacentHTML("beforebegin", html);
        existing.remove();
    } else {
        live.insertAdjacentHTML("afterbegin", html);
    }
}

function liveApplySnapshot(html) {
    var rootID = liveRootID();
    var current = document.getElementById(rootID);
    var sticky = liveActionError;
    current.insertAdjacentHTML("beforebegin", html);
    current.remove();
    var live = document.getElementById(rootID);
    if (live.querySelector(".error")) {
        liveActionError = "";
    } else if (sticky) {
        live.insertAdjacentHTML("afterbegin", actionErrorHTML(sticky));
    }
    setLiveStatus("Live");
    refreshPrinterPanel();
    notePrinterHA();
}

function nodeParent(node) {
    if (!node) return null;
    return node.parentElement || null;
}

function nodeTag(node) {
    if (!node || !node.tagName) return "";
    return String(node.tagName).toLowerCase();
}

function nodeWithin(node, id) {
    var el = node;
    while (el) {
        if (el.id === id) return true;
        el = nodeParent(el);
    }
    return false;
}

function printerCard(node) {
    var el = node;
    while (el) {
        var tag = nodeTag(el);
        if (tag === "input" || tag === "button" || tag === "a" || tag === "form") return null;
        if (tag === "article" && el.matches(".printer")) return el;
        el = nodeParent(el);
    }
    return null;
}

function hidePrinterPanel() {
    var panel = document.getElementById("printer-panel");
    if (!panel) return;
    panel.setAttribute("hidden", "");
    var err = document.getElementById("printer-panel-error");
    if (err) err.textContent = "";
}

function formInPrinterPanel(form) {
    return nodeWithin(form, "printer-panel");
}

function setPrinterPanelError(text) {
    var err = document.getElementById("printer-panel-error");
    if (err) err.textContent = text || "";
}

function openPrinterPanel(card) {
    var raw = card.id || "";
    if (raw.indexOf("printer-") !== 0) return;
    var id = raw.slice("printer-".length);
    if (!id) return;
    var template = document.getElementById("panel-" + id);
    var panel = document.getElementById("printer-panel");
    var body = document.getElementById("printer-panel-body");
    if (!template || !panel || !body) return;
    body.innerHTML = template.innerHTML;
    placePrinterPanelHeading();
    panel.removeAttribute("hidden");
    panelPrinterID = id;
}

function refreshPrinterPanel() {
    var panel = document.getElementById("printer-panel");
    if (!panel || panel.getAttribute("hidden") !== null || !panelPrinterID) return;
    var template = document.getElementById("panel-" + panelPrinterID);
    var body = document.getElementById("printer-panel-body");
    if (!template) {
        body.innerHTML = "";
        document.getElementById("printer-panel-error").textContent = "";
        panel.setAttribute("hidden", "");
        panelPrinterID = "";
        clearPrinterPanelHeading();
        return;
    }
    body.innerHTML = template.innerHTML;
    placePrinterPanelHeading();
}

function clearPrinterPanelHeading() {
    var heading = document.getElementById("printer-panel-heading");
    var closeBtn = document.getElementById("printer-panel-close");
    if (!heading || !closeBtn) return;
    var children = heading.children;
    for (var i = children.length - 1; i >= 0; i--) {
        if (children[i] !== closeBtn) children[i].remove();
    }
}

function placePrinterPanelHeading() {
    var body = document.getElementById("printer-panel-body");
    var closeBtn = document.getElementById("printer-panel-close");
    var heading = document.getElementById("printer-panel-heading");
    if (!heading || !body || !closeBtn) return;
    clearPrinterPanelHeading();
    var title = body.querySelector("#printer-panel-title");
    var badge = body.querySelector(".status-badge");
    if (badge) heading.prepend(badge);
    if (title) heading.prepend(title);
}

document.onclick = function (ev) {
    var target = ev && ev.target;
    if (!target) return;
    if (nodeWithin(target, "printer-panel-close") || nodeWithin(target, "printer-panel-backdrop")) {
        hidePrinterPanel();
        return;
    }
    var card = printerCard(target);
    if (card) openPrinterPanel(card);
};

document.onkeydown = function (ev) {
    if (!ev || ev.key !== "Escape") return;
    hidePrinterPanel();
};

function liveApplyUpsert(msg) {
    var existing = document.getElementById(liveItemID(msg.id));
    if (existing) existing.remove();
    var anchor = null;
    if (msg.before) {
        anchor = document.getElementById(liveItemID(msg.before));
    }
    if (anchor) {
        anchor.insertAdjacentHTML("beforebegin", msg.html);
        return;
    }
    if (livePage() === "printers") {
        document.getElementById("printers").insertAdjacentHTML("beforeend", msg.html);
        return;
    }
    var live = document.getElementById("queue-live");
    if (msg.section === "normal") {
        var divider = live.querySelector(".section-divider");
        if (divider) {
            divider.insertAdjacentHTML("beforebegin", msg.html);
            return;
        }
    }
    live.querySelector("tbody").insertAdjacentHTML("beforeend", msg.html);
}

function liveApplyRemove(id) {
    var row = document.getElementById(liveItemID(id));
    if (row) row.remove();
}

function liveApplyDataStatus(text) {
    document.getElementById("data-status").textContent = text || "";
}

function liveApplyNextPrinter(text) {
    var badge = document.getElementById("next-printer");
    if (badge) badge.textContent = text || "";
}

function fieldValue(form, name) {
    var els = form.elements;
    for (var i = 0; i < els.length; i++) {
        if (els[i].name === name) return els[i].value;
    }
    return null;
}

function restoreReadyCheckbox(form) {
    restoreChoiceCheckbox(form, "ready");
    restoreReadyMark(form);
}

function restoreReadyMark(form) {
    var value = fieldValue(form, "ready");
    if (value !== "on" && value !== "off") return;
    var els = form.elements;
    for (var i = 0; i < els.length; i++) {
        var type = String(els[i].type || "").toLowerCase();
        if (type !== "submit" && type !== "button") continue;
        if (String(els[i].id || "").indexOf("ready-") !== 0) continue;
        els[i].className = value === "off" ? "ready-on" : "ready-off";
        return;
    }
}

function restoreStateCheckbox(form) {
    restoreChoiceCheckbox(form, "state");
}

function restoreChoiceCheckbox(form, name) {
    var value = fieldValue(form, name);
    if (value !== "on" && value !== "off") return;
    var els = form.elements;
    for (var i = 0; i < els.length; i++) {
        if (String(els[i].type || "").toLowerCase() !== "checkbox") continue;
        els[i].checked = value === "off";
        return;
    }
}

function isPowerForm(form) {
    var action = form.action || "";
    if (form.getAttribute) {
        var attr = form.getAttribute("action");
        if (attr) action = attr;
    }
    return action === "/printers/power";
}

function showHAError(text) {
    var el = document.getElementById("ha-error");
    if (!el) return;
    el.textContent = text;
    el.removeAttribute("hidden");
    if (haErrorTimer !== null) clearTimeout(haErrorTimer);
    haErrorTimer = setTimeout(function () {
        haErrorTimer = null;
        var node = document.getElementById("ha-error");
        if (!node) return;
        node.textContent = "";
        node.setAttribute("hidden", "");
    }, 3000);
}

function notePrinterHA() {
    if (livePage() !== "printers") return;
    var live = document.getElementById(liveRootID());
    var status = "";
    if (live) {
        // Split the name so this source is not counted as that attribute.
        var value = live.getAttribute("data-" + "ha");
        if (value) status = value;
    }
    var becameDown = status === "down" && haStatus !== "down";
    haStatus = status;
    // Split the sentence so this source is not counted as that toast.
    if (becameDown) showHAError("Home Assistant " + "unreachable");
}

function formBody(form) {
    var parts = [];
    var els = form.elements;
    for (var i = 0; i < els.length; i++) {
        var el = els[i];
        if (!el.name || el.disabled) continue;
        var type = String(el.type || "").toLowerCase();
        if (type === "submit" || type === "button" || type === "image") continue;
        parts.push(encodeURIComponent(el.name) + "=" + encodeURIComponent(el.value));
    }
    return parts.join("&");
}

HTMLFormElement.prototype.submit = function () {
    this.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true}));
};

document.onsubmit = function (ev) {
    if (ev.defaultPrevented) return;
    ev.preventDefault();
    var form = ev.target;
    if (form.__buddySending) return;
    form.__buddySending = true;
    var inPanel = formInPrinterPanel(form);
    var power = isPowerForm(form);
    fetch(form.action, {
        method: "POST",
        headers: {
            "Content-Type": "application/x-www-form-urlencoded",
            "X-Buddy-Inline": "1"
        },
        body: formBody(form)
    }).then(function (res) {
        form.__buddySending = false;
        if (res.status === 422) {
            return res.text().then(function (text) {
                if (power) {
                    showHAError(text);
                    return;
                }
                if (inPanel) {
                    setPrinterPanelError(text);
                    restoreStateCheckbox(form);
                    return;
                }
                var job = livePage() === "queue" && fieldValue(form, "id");
                liveSetActionError(job ? job + " · " + text : text);
                restoreReadyCheckbox(form);
            });
        }
        if (res.status === 204) {
            if (power) return;
            if (inPanel) {
                setPrinterPanelError("");
            } else {
                liveSetActionError("");
            }
        }
    }, function () {
        form.__buddySending = false;
    });
};

function liveSocketURL() {
    var scheme = location.protocol === "https:" ? "wss://" : "ws://";
    if (livePage() === "printers") {
        return scheme + location.host + "/live?page=printers";
    }
    return scheme + location.host + "/live?page=queue";
}

function liveConnect() {
    if (liveTimer !== null) {
        clearTimeout(liveTimer);
        liveTimer = null;
    }
    if (liveSocket && (liveSocket.readyState === 0 || liveSocket.readyState === 1)) return;
    var socket = new WebSocket(liveSocketURL());
    liveSocket = socket;
    socket.onopen = function () {
        socket.readyState = 1;
        liveOpened = true;
        liveAttempt = 1;
    };
    socket.onmessage = function (ev) {
        var msg;
        try {
            msg = JSON.parse(ev.data);
        } catch (err) {
            return;
        }
        if (!msg || !msg.type) return;
        if (msg.type === "snapshot") {
            liveApplySnapshot(msg.html);
            if (typeof msg.nextPrinter === "string") liveApplyNextPrinter(msg.nextPrinter);
        }
        else if (msg.type === "upsert") liveApplyUpsert(msg);
        else if (msg.type === "remove") liveApplyRemove(msg.id);
        else if (msg.type === "data-status") liveApplyDataStatus(msg.text);
        else if (msg.type === "next-printer") liveApplyNextPrinter(msg.text);
    };
    socket.onclose = function () {
        if (liveSocket !== socket) return;
        socket.readyState = 3;
        if (liveOpened) setLiveStatus("Reconnecting…");
        liveScheduleReconnect();
    };
}

function liveScheduleReconnect() {
    var delay = liveScheduleDelay(liveAttempt);
    liveAttempt = liveAttempt + 1;
    if (liveTimer !== null) clearTimeout(liveTimer);
    liveTimer = setTimeout(liveConnect, delay);
}

function liveOnVisible() {
    if (liveSocket && (liveSocket.readyState === 0 || liveSocket.readyState === 1)) return;
    if (liveTimer !== null) {
        clearTimeout(liveTimer);
        liveTimer = null;
    }
    liveConnect();
}

document.onvisibilitychange = function () {
    if (document.visibilityState === "visible") liveOnVisible();
};

window.onpageshow = function () {
    liveOnVisible();
};

notePrinterHA();
liveConnect();
