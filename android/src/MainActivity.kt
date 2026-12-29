package dev.callsign.companion

import android.app.Activity
import android.content.Context
import android.content.Intent
import android.content.SharedPreferences
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.net.VpnService
import android.os.Build
import android.os.Bundle
import android.util.TypedValue
import android.view.Gravity
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.TextView
import org.json.JSONArray
import org.json.JSONObject
import java.net.HttpURLConnection
import java.net.Inet4Address
import java.net.NetworkInterface
import java.net.URL
import java.util.Collections
import java.util.concurrent.Callable
import java.util.concurrent.ExecutorCompletionService
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

/**
 * MainActivity: Zero-touch Android Split-DNS Companion UI (v1.4.0).
 *
 * - Reads bundled assets/callsign.json (including multi-extension domains array) on first run.
 * - Handles callsign://configure?ip=...&domains=x,john&id=... QR/browser deep links.
 * - Auto-scans Wi-Fi on first launch when no daemons are saved yet, and reads the
 *   multi-extension `domains` array from /api/identity.
 * - Detects active Tailscale/VPN tunnels so users know when Tailscale Split-DNS is
 *   already handling routing without needing Callsign's VPN slot.
 */
class MainActivity : Activity() {

    companion object {
        private const val PREFS_NAME = "callsign_prefs"
        private const val KEY_DAEMON_IP = "daemon_ip"
        private const val KEY_DOMAIN = "domain"
        private const val KEY_INSTANCE_ID = "instance_id"
        private const val KEY_DAEMONS = "daemons_json"
        private const val KEY_ENABLED = "vpn_enabled"
        private const val VPN_REQUEST_CODE = 1001
    }

    private lateinit var ipInput: EditText
    private lateinit var domainInput: EditText
    private lateinit var statusLabel: TextView
    private lateinit var debugLabel: TextView
    private lateinit var toggleButton: Button
    private lateinit var discoverButton: Button
    private lateinit var daemonListLayout: LinearLayout

    private val scanExecutor = Executors.newCachedThreadPool()

    private var isVpnEnabled = false
    private val daemons = mutableListOf<DaemonEntry>()

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        val prefs = getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val firstRun = !prefs.contains(KEY_DAEMONS) && !prefs.contains(KEY_DAEMON_IP)
        loadBundledAssetsIfFirstRun(prefs)
        loadDaemons(prefs)
        isVpnEnabled = prefs.getBoolean(KEY_ENABLED, false)

        var launchedFromDeepLink = false
        intent?.data?.let { uri ->
            if (uri.scheme == "callsign" && uri.host == "configure") {
                val ip = uri.getQueryParameter("ip")?.trim()?.takeIf { it.isNotBlank() }
                if (ip != null) {
                    val rawDomains = uri.getQueryParameter("domains") ?: uri.getQueryParameter("domain") ?: "x"
                    val domains = DaemonEntry.parseDomains(rawDomains).ifEmpty { listOf("x") }
                    val id = uri.getQueryParameter("id")?.trim() ?: ""
                    upsertDaemon(DaemonEntry(ip, domains, id))
                    persistDaemons(prefs)
                    launchedFromDeepLink = true
                }
            }
        }

        val first = daemons.firstOrNull()
        buildMinimalistLayout(
            first?.ip ?: "192.168.1.159",
            first?.domains?.joinToString(",") ?: "x"
        )
        renderDaemonList()
        refreshDebugLabel()

        if (launchedFromDeepLink) {
            startVpnFlow()
        } else if (firstRun && daemons.isEmpty()) {
            discoverDaemons(autoEnableIfFound = false)
        }
    }

    override fun onResume() {
        super.onResume()
        refreshDebugLabel()
    }

    private fun loadDaemons(prefs: SharedPreferences) {
        daemons.clear()
        daemons.addAll(DaemonEntry.listFromJson(prefs.getString(KEY_DAEMONS, null)))
        if (daemons.isEmpty()) {
            val ip = prefs.getString(KEY_DAEMON_IP, null)?.trim()?.takeIf { it.isNotBlank() }
            if (ip != null) {
                val domains = DaemonEntry.parseDomains(prefs.getString(KEY_DOMAIN, "x") ?: "x")
                val id = prefs.getString(KEY_INSTANCE_ID, "") ?: ""
                daemons.add(DaemonEntry(ip, domains, id))
                persistDaemons(prefs)
            }
        }
    }

    private fun persistDaemons(prefs: SharedPreferences = getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)) {
        val editor = prefs.edit().putString(KEY_DAEMONS, DaemonEntry.listToJson(daemons))
        daemons.firstOrNull()?.let { first ->
            editor.putString(KEY_DAEMON_IP, first.ip)
                .putString(KEY_DOMAIN, first.domains.joinToString(","))
                .putString(KEY_INSTANCE_ID, first.instanceId)
        }
        editor.apply()
    }

    private fun upsertDaemon(entry: DaemonEntry) {
        val idx = daemons.indexOfFirst {
            (entry.instanceId.isNotEmpty() && it.instanceId == entry.instanceId) || it.ip == entry.ip
        }
        if (idx >= 0) {
            val old = daemons[idx]
            daemons[idx] = DaemonEntry(
                ip = entry.ip,
                domains = if (entry.domains.isNotEmpty()) entry.domains else old.domains,
                instanceId = if (entry.instanceId.isNotEmpty()) entry.instanceId else old.instanceId
            )
        } else {
            daemons.add(entry)
        }
    }

    private fun loadBundledAssetsIfFirstRun(prefs: SharedPreferences) {
        if (prefs.contains(KEY_DAEMON_IP) || prefs.contains(KEY_DAEMONS)) return
        try {
            val jsonText = assets.open("callsign.json").bufferedReader().use { it.readText() }
            val obj = JSONObject(jsonText)
            val ip = obj.optString("lanIp", "").trim()
            val domains = mutableListOf<String>()
            val arr = obj.optJSONArray("domains")
            if (arr != null) {
                for (i in 0 until arr.length()) {
                    val d = arr.optString(i, "").trim().trim('.').lowercase()
                    if (d.isNotEmpty()) domains.add(d)
                }
            }
            if (domains.isEmpty()) {
                val single = obj.optString("domain", "x").trim().trim('.').lowercase()
                if (single.isNotEmpty()) domains.addAll(DaemonEntry.parseDomains(single))
            }
            val id = obj.optString("instanceId", "").trim()
            if (ip.isNotEmpty()) {
                val entries = listOf(DaemonEntry(ip, domains.distinct().ifEmpty { listOf("x") }, id))
                prefs.edit()
                    .putString(KEY_DAEMONS, DaemonEntry.listToJson(entries))
                    .putString(KEY_DAEMON_IP, ip)
                    .putString(KEY_DOMAIN, entries.first().domains.joinToString(","))
                    .putString(KEY_INSTANCE_ID, id)
                    .apply()
            }
        } catch (_: Exception) {
            // Optional bundled config; ignore if absent.
        }
    }

    private fun hasOtherActiveVpn(): Boolean {
        return try {
            val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager
            val active = cm.activeNetwork ?: return false
            val caps = cm.getNetworkCapabilities(active) ?: return false
            caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN) && !isVpnEnabled
        } catch (_: Exception) {
            false
        }
    }

    private fun buildMinimalistLayout(initialIp: String, initialDomain: String) {
        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(Color.parseColor("#0B0F19"))
            setPadding(dp(24), dp(36), dp(24), dp(24))
        }

        val title = TextView(this).apply {
            text = "Callsign"
            setTextColor(Color.WHITE)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 28f)
            typeface = Typeface.DEFAULT_BOLD
        }
        root.addView(title)

        val subtitle = TextView(this).apply {
            text = if (hasOtherActiveVpn()) {
                "Another VPN (e.g. Tailscale) is active — configure Split-DNS in Tailscale Admin for zero-app routing."
            } else {
                "Zero-touch split-DNS for your home Wi-Fi (Evil-Twin protected)"
            }
            setTextColor(Color.parseColor(if (hasOtherActiveVpn()) "#FBBF24" else "#94A3B8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            setPadding(0, dp(4), 0, dp(24))
        }
        root.addView(subtitle)

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = GradientDrawable().apply {
                setColor(Color.parseColor("#111827"))
                cornerRadius = dp(16).toFloat()
            }
            setPadding(dp(20), dp(20), dp(20), dp(20))
        }

        val ipLabel = TextView(this).apply {
            text = "Callsign Host LAN IP"
            setTextColor(Color.parseColor("#CBD5E1"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
        }
        card.addView(ipLabel)

        val ipRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
        }
        ipInput = EditText(this).apply {
            setText(initialIp)
            setTextColor(Color.WHITE)
            setHintTextColor(Color.parseColor("#64748B"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15f)
            typeface = Typeface.MONOSPACE
        }
        ipRow.addView(ipInput, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        discoverButton = Button(this).apply {
            text = "Auto-Discover"
            isAllCaps = false
            setTextColor(Color.parseColor("#38BDF8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            background = GradientDrawable().apply {
                setColor(Color.parseColor("#1E293B"))
                cornerRadius = dp(10).toFloat()
            }
            setOnClickListener { discoverDaemons(autoEnableIfFound = false) }
        }
        ipRow.addView(
            discoverButton,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT)
                .apply { leftMargin = dp(8) }
        )
        card.addView(ipRow)

        val domainLabel = TextView(this).apply {
            text = "Custom Extensions (comma-separated, e.g. x,john,home)"
            setTextColor(Color.parseColor("#CBD5E1"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            setPadding(0, dp(12), 0, 0)
        }
        card.addView(domainLabel)

        domainInput = EditText(this).apply {
            setText(initialDomain)
            setTextColor(Color.WHITE)
            setHintTextColor(Color.parseColor("#64748B"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15f)
            typeface = Typeface.MONOSPACE
        }
        card.addView(domainInput)

        val listLabel = TextView(this).apply {
            text = "Known Daemons"
            setTextColor(Color.parseColor("#CBD5E1"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            setPadding(0, dp(16), 0, dp(4))
        }
        card.addView(listLabel)

        daemonListLayout = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
        }
        card.addView(daemonListLayout)

        toggleButton = Button(this).apply {
            text = if (isVpnEnabled) "Turn Off" else "Enable Home DNS"
            isAllCaps = false
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 16f)
            typeface = Typeface.DEFAULT_BOLD
            setPadding(0, dp(14), 0, dp(14))
            setOnClickListener {
                if (isVpnEnabled) stopVpnFlow() else startVpnFlow()
            }
        }
        card.addView(
            toggleButton,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT)
                .apply { topMargin = dp(20) }
        )

        statusLabel = TextView(this).apply {
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            setPadding(0, dp(14), 0, 0)
        }
        card.addView(statusLabel)

        debugLabel = TextView(this).apply {
            setTextColor(Color.parseColor("#64748B"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            typeface = Typeface.MONOSPACE
            setPadding(0, dp(6), 0, 0)
        }
        card.addView(debugLabel)

        updateUiState(isVpnEnabled)
        root.addView(card)
        setContentView(root)
    }

    private fun renderDaemonList() {
        if (!::daemonListLayout.isInitialized) return
        daemonListLayout.removeAllViews()
        if (daemons.isEmpty()) {
            daemonListLayout.addView(TextView(this).apply {
                text = "None yet — tap Auto-Discover, scan /setup QR, or enter an IP above."
                setTextColor(Color.parseColor("#64748B"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
                setPadding(0, dp(4), 0, 0)
            })
            return
        }
        for (entry in daemons) {
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, dp(4), 0, dp(4))
            }
            val label = TextView(this).apply {
                val doms = entry.domains.joinToString(", ") { ".$it" }
                text = if (doms.isEmpty()) entry.ip else "${entry.ip} — $doms"
                setTextColor(Color.parseColor("#E2E8F0"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
                typeface = Typeface.MONOSPACE
            }
            row.addView(label, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
            val remove = Button(this).apply {
                text = "Remove"
                isAllCaps = false
                setTextColor(Color.parseColor("#F87171"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                background = GradientDrawable().apply {
                    setColor(Color.parseColor("#1E293B"))
                    cornerRadius = dp(8).toFloat()
                }
                setOnClickListener {
                    daemons.remove(entry)
                    persistDaemons()
                    renderDaemonList()
                }
            }
            row.addView(remove)
            row.setOnClickListener {
                ipInput.setText(entry.ip)
                domainInput.setText(entry.domains.joinToString(","))
            }
            daemonListLayout.addView(row)
        }
    }

    private fun enteredDomains(): String =
        DaemonEntry.parseDomains(domainInput.text.toString()).ifEmpty { listOf("x") }.joinToString(",")

    private fun upsertFromFields() {
        val ip = ipInput.text.toString().trim().ifEmpty { "192.168.1.159" }
        val domains = DaemonEntry.parseDomains(enteredDomains())
        val knownId = daemons.firstOrNull { it.ip == ip }?.instanceId ?: ""
        upsertDaemon(DaemonEntry(ip, domains, knownId))
    }

    private fun startVpnFlow() {
        upsertFromFields()
        domainInput.setText(enteredDomains())
        persistDaemons()
        renderDaemonList()
        getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE).edit()
            .putBoolean(KEY_ENABLED, true)
            .apply()

        val prepareIntent = VpnService.prepare(this)
        if (prepareIntent != null) {
            startActivityForResult(prepareIntent, VPN_REQUEST_CODE)
        } else {
            onActivityResult(VPN_REQUEST_CODE, RESULT_OK, null)
        }
    }

    private fun stopVpnFlow() {
        getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE).edit()
            .putBoolean(KEY_ENABLED, false)
            .apply()

        val stopIntent = Intent(this, CallsignVpnService::class.java).apply {
            action = CallsignVpnService.ACTION_STOP
        }
        startService(stopIntent)
        updateUiState(false)
    }

    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode == VPN_REQUEST_CODE && resultCode == RESULT_OK) {
            val startIntent = Intent(this, CallsignVpnService::class.java).apply {
                action = CallsignVpnService.ACTION_START
                putExtra(CallsignVpnService.EXTRA_DAEMONS_JSON, DaemonEntry.listToJson(daemons))
                daemons.firstOrNull()?.let { first ->
                    putExtra(CallsignVpnService.EXTRA_DAEMON_IP, first.ip)
                    putExtra(CallsignVpnService.EXTRA_DOMAIN, first.domains.joinToString(","))
                    putExtra(CallsignVpnService.EXTRA_EXPECTED_INSTANCE_ID, first.instanceId)
                }
            }
            startService(startIntent)
            updateUiState(true)
        } else if (requestCode == VPN_REQUEST_CODE) {
            updateUiState(false)
        }
    }

    private fun updateUiState(enabled: Boolean) {
        isVpnEnabled = enabled
        val doms = enteredDomains().split(",").joinToString(", .", prefix = ".")
        if (enabled) {
            toggleButton.text = "Turn Off"
            toggleButton.setBackgroundColor(Color.parseColor("#334155"))
            toggleButton.setTextColor(Color.WHITE)
            statusLabel.text = "● Active on Home Wi-Fi ($doms & .local)"
            statusLabel.setTextColor(Color.parseColor("#34D399"))
        } else {
            toggleButton.text = "Enable Home DNS"
            toggleButton.setBackgroundColor(Color.parseColor("#38BDF8"))
            toggleButton.setTextColor(Color.parseColor("#082F49"))
            statusLabel.text = "○ Off (dormant until verified on Wi-Fi)"
            statusLabel.setTextColor(Color.parseColor("#94A3B8"))
        }
        refreshDebugLabel()
    }

    private data class FoundDaemon(val ip: String, val domains: List<String>, val instanceId: String)

    private fun discoverDaemons(autoEnableIfFound: Boolean) {
        discoverButton.isEnabled = false
        statusLabel.text = "◌ Scanning this Wi-Fi for Callsign…"
        statusLabel.setTextColor(Color.parseColor("#94A3B8"))
        scanExecutor.execute {
            val found = scanForCallsign()
            runOnUiThread {
                discoverButton.isEnabled = true
                if (found.isNotEmpty()) {
                    for (hit in found) {
                        upsertDaemon(DaemonEntry(hit.ip, hit.domains, hit.instanceId))
                    }
                    persistDaemons()
                    renderDaemonList()
                    val first = found.first()
                    ipInput.setText(first.ip)
                    val mergedText = daemons.firstOrNull { it.ip == first.ip }?.domains?.joinToString(",")
                        ?: first.domains.joinToString(",")
                    domainInput.setText(mergedText)
                    val extSummary = first.domains.joinToString(", ") { ".$it" }
                    statusLabel.text = if (found.size == 1) {
                        "● Found Callsign at ${first.ip} ($extSummary)"
                    } else {
                        "● Found ${found.size} Callsign daemons — all added"
                    }
                    statusLabel.setTextColor(Color.parseColor("#34D399"))
                    if (autoEnableIfFound && !isVpnEnabled) {
                        startVpnFlow()
                    }
                } else {
                    statusLabel.text = "○ No Callsign found on this Wi-Fi — enter an IP manually"
                    statusLabel.setTextColor(Color.parseColor("#F87171"))
                }
            }
        }
    }

    private fun scanForCallsign(): List<FoundDaemon> {
        val prefix = wifiSubnetPrefix() ?: return emptyList()
        val pool = Executors.newFixedThreadPool(32)
        return try {
            val ecs = ExecutorCompletionService<FoundDaemon?>(pool)
            for (host in 1..254) {
                val ip = "$prefix$host"
                ecs.submit(Callable { probeIdentity(ip) })
            }
            val hits = mutableListOf<FoundDaemon>()
            for (i in 1..254) {
                val future = ecs.poll(15, TimeUnit.SECONDS) ?: break
                val hit = try { future.get() } catch (_: Exception) { null }
                if (hit != null && hits.none { it.instanceId == hit.instanceId || it.ip == hit.ip }) {
                    hits.add(hit)
                }
            }
            hits
        } catch (_: Exception) {
            emptyList()
        } finally {
            pool.shutdownNow()
        }
    }

    private fun probeIdentity(ip: String): FoundDaemon? {
        return try {
            val conn = (URL("http://$ip/api/identity").openConnection() as HttpURLConnection).apply {
                connectTimeout = 700
                readTimeout = 700
                requestMethod = "GET"
            }
            if (conn.responseCode != 200) return null
            val body = conn.inputStream.bufferedReader().use { it.readText() }
            val json = JSONObject(body)
            val id = json.optString("instanceId", "").trim()
            if (!id.startsWith("cs-") && !id.startsWith("ln-")) return null

            val domains = mutableListOf<String>()
            val arr: JSONArray? = json.optJSONArray("domains")
            if (arr != null) {
                for (i in 0 until arr.length()) {
                    val d = arr.optString(i, "").trim().trim('.').lowercase()
                    if (d.isNotEmpty()) domains.add(d)
                }
            }
            val primary = json.optString("domain", "").trim().trim('.').lowercase()
            if (primary.isNotEmpty()) {
                domains.addAll(DaemonEntry.parseDomains(primary))
            }
            val distinct = domains.distinct()
            if (distinct.isNotEmpty()) FoundDaemon(ip, distinct, id) else null
        } catch (_: Exception) {
            null
        }
    }

    private fun wifiSubnetPrefix(): String? {
        return try {
            val candidates = mutableListOf<String>()
            for (iface in Collections.list(NetworkInterface.getNetworkInterfaces())) {
                if (!iface.isUp || iface.isLoopback) continue
                if (iface.name.startsWith("tun") || iface.name.startsWith("ppp")) continue
                for (addr in Collections.list(iface.inetAddresses)) {
                    if (addr !is Inet4Address || addr.isLoopbackAddress) continue
                    val ip = addr.hostAddress ?: continue
                    if (ip == "10.254.254.1") continue
                    val isPrivate = ip.startsWith("192.168.") || ip.startsWith("10.") ||
                        ip.matches(Regex("^172\\.(1[6-9]|2\\d|3[01])\\..*"))
                    if (isPrivate) {
                        candidates.add(ip.substringBeforeLast('.') + ".")
                    }
                }
            }
            candidates.firstOrNull { it.startsWith("192.168.") } ?: candidates.firstOrNull()
        } catch (_: Exception) {
            null
        }
    }

    private fun refreshDebugLabel() {
        if (!::debugLabel.isInitialized) return
        val prefs = getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val state = prefs.getString("dbg_state", "—") ?: "—"
        debugLabel.text = "daemon link: $state"
    }

    private fun dp(value: Int): Int {
        return TypedValue.applyDimension(
            TypedValue.COMPLEX_UNIT_DIP,
            value.toFloat(),
            resources.displayMetrics
        ).toInt()
    }
}
