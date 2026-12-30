package ru.qd.client;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.graphics.drawable.Icon;
import android.app.PendingIntent;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.os.Build;
import android.net.ConnectivityManager;
import android.net.IpPrefix;
import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.NetworkRequest;
import android.net.RouteInfo;
import android.net.VpnService;
import android.os.Handler;
import android.os.Looper;
import android.os.PowerManager;
import android.os.ParcelFileDescriptor;
import android.os.Process;
import android.util.Log;

import java.net.Inet6Address;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.function.Consumer;

import org.json.JSONArray;
import org.json.JSONObject;

import qdmobile.Client;

public class TunnelService extends VpnService {

    public static final String ACTION_START = "ru.qd.client.START";
    public static final String ACTION_STOP = "ru.qd.client.STOP";
    public static final String ACTION_IDLE = "ru.qd.client.IDLE";

    static final String TAG = "qd";



    private static volatile TunnelService live;

    private long resumeRequest;
    private ParcelFileDescriptor held;
    private final ExecutorService turns = Executors.newSingleThreadExecutor();
    private final ExecutorService networkEvents = Executors.newSingleThreadExecutor();
    private volatile Thread watch;
    private ConnectivityManager.NetworkCallback watcher;
    private volatile Network carrier;

    public static TunnelService current() {
        return live;
    }

    void stopTunnel() {
        Boot.cancel(this);
        bringDown();
    }

    @Override
    public void onCreate() {
        super.onCreate();
        live = this;
        watchNetwork();
    }

    private void watchNetwork() {
        ConnectivityManager net = getSystemService(ConnectivityManager.class);
        if (net == null || watcher != null) {
            return;
        }

        watcher = new ConnectivityManager.NetworkCallback() {
            private String kind;
            private String sent;
            private LinkState link;
            private LinkState reported;
            private boolean validated;
            private boolean suspended;

            @Override
            public void onAvailable(Network network) {
                if (watcher != this || network.equals(carrier)) {
                    return;
                }
                carrier = network;
                kind = sent = null;
                link = reported = null;
                setUnderlyingNetworks(new Network[]{network});
            }

            @Override
            public void onCapabilitiesChanged(Network network, NetworkCapabilities caps) {
                if (watcher != this || !network.equals(carrier)) {
                    return;
                }
                if (caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)) {
                    kind = "wifi";
                } else if (caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)) {
                    kind = "cell";
                } else if (caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)) {
                    kind = "eth";
                } else {
                    kind = "other";
                }
                boolean ready = caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED);
                boolean paused = !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_SUSPENDED);
                boolean recovered = (ready && !validated) || (suspended && !paused);
                validated = ready;
                suspended = paused;
                report(network, recovered);
            }

            @Override
            public void onLinkPropertiesChanged(Network network, LinkProperties properties) {
                if (watcher != this || !network.equals(carrier)) {
                    return;
                }
                link = LinkState.from(properties);
                report(network, false);
            }

            private void report(Network network, boolean recovered) {
                if (kind == null || link == null) {
                    return;
                }
                String tag = kind + ":" + network;
                boolean update = tag.equals(sent);
                if (update && !recovered && link.equals(reported)) {
                    return;
                }
                sent = tag;
                reported = link;
                Core.say(TunnelService.this, "java: " + tag + " " + link.summary()
                        + " validated=" + validated + " suspended=" + suspended);
                deliver(client -> {
                    if (update) {
                        client.networkUpdated(tag);
                    } else {
                        client.networkChanged(tag);
                    }
                });
            }

            @Override
            public void onLost(Network network) {
                if (watcher != this) {
                    return;
                }
                if (network.equals(carrier)) {
                    carrier = null;
                    kind = sent = null;
                    link = reported = null;
                    setUnderlyingNetworks(null);
                }
                String gone = String.valueOf(network);
                deliver(client -> client.networkLost(gone));
            }
        };

        NetworkRequest under = new NetworkRequest.Builder()
                .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
                .build();

        try {
            net.registerBestMatchingNetworkCallback(under, watcher,
                    new Handler(Looper.getMainLooper()));
        } catch (Exception e) {
            Log.e(TAG, "network callback", e);
            watcher = null;
        }
    }

    private void deliver(Consumer<Client> change) {
        networkEvents.execute(() -> {
            try {
                Client client = Core.client(this);
                if (live == this && !networkEvents.isShutdown()) {
                    change.accept(client);
                }
            } catch (Exception e) {
                Log.e(TAG, "network event", e);
            }
        });
    }

    private record LinkState(String name, int mtu, IpPrefix nat64, Set<String> addresses,
                             Set<RouteInfo> routes, List<InetAddress> dns, String domains,
                             boolean privateDns, String privateServer) {

        static LinkState from(LinkProperties link) {
            Set<String> addresses = new HashSet<>();
            for (LinkAddress addr : link.getLinkAddresses()) {
                addresses.add(addr.getAddress().getHostAddress() + "/" + addr.getPrefixLength()
                        + "/" + addr.getFlags());
            }
            return new LinkState(link.getInterfaceName(), link.getMtu(), link.getNat64Prefix(),
                    addresses, new HashSet<>(link.getRoutes()), List.copyOf(link.getDnsServers()),
                    link.getDomains(), link.isPrivateDnsActive(), link.getPrivateDnsServerName());
        }

        String summary() {
            boolean v4 = false;
            boolean v6 = false;
            for (RouteInfo route : routes) {
                if (route.isDefaultRoute()) {
                    if (route.getDestination().getAddress() instanceof Inet6Address) {
                        v6 = true;
                    } else {
                        v4 = true;
                    }
                }
            }
            return "iface=" + name + " mtu=" + mtu + " addresses=" + addresses.size()
                    + " default4=" + v4 + " default6=" + v6 + " nat64=" + (nat64 != null)
                    + " dns=" + dns.size();
        }
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        String action = intent == null ? ACTION_IDLE : intent.getAction();
        long request = intent == null ? 0 : intent.getLongExtra(Boot.REQUEST, 0);

        if (ACTION_STOP.equals(action)) {
            stopTunnel();
            return START_STICKY;
        }

        if (!showNote() && !Core.up() && !Core.turning()) {
            Boot.finish(this, request, false);
            stopSelfResult(startId);
            return START_NOT_STICKY;
        }

        if (ACTION_IDLE.equals(action)) {
            new Thread(new Runnable() {
                @Override
                public void run() {
                    Core.readExit(TunnelService.this);
                    Core.repaint(TunnelService.this);
                }
            }).start();
            return START_STICKY;
        }

        if (request == 0 || Boot.claim(request)) {
            if (request != 0) {
                resumeRequest = request;
            }
            bringUp(request);
        }
        return START_STICKY;
    }

    @Override
    public void onDestroy() {
        Boot.finish(this, resumeRequest, false);
        if (watcher != null) {
            try {
                getSystemService(ConnectivityManager.class).unregisterNetworkCallback(watcher);
            } catch (Exception ignored) {
            }
            watcher = null;
        }
        networkEvents.shutdownNow();
        bringDown();
        live = null;
        super.onDestroy();
    }

    @Override
    public void onRevoke() {
        stopTunnel();
        super.onRevoke();
    }

    int establish(String plan) {
        try {
            JSONObject p = new JSONObject(plan);

            Builder builder = new Builder();
            builder.addAddress(p.getString("localIp"), p.getInt("prefix"));
            builder.addRoute("0.0.0.0", 0);
            builder.addDnsServer(p.getString("dns"));

            try {
                String six = p.optString("localIp6", "");
                if (six.isEmpty()) {
                    builder.addAddress("fd00:7::2", 64);
                    builder.addRoute("::", 0);
                    Core.say(this, "java: v6 held by the tunnel and dropped there, the node gave no v6");
                } else {
                    builder.addAddress(six, p.getInt("prefix6"));
                    builder.addRoute("::", 0);
                    Core.say(this, "java: v6 rides the tunnel as " + six);
                }
            } catch (Exception e) {
                Log.e(TAG, "v6", e);
                Core.say(this, "java: v6 could not be held: " + e.getMessage());
            }

            JSONArray peers = p.optJSONArray("peers");
            int spared = 0;
            for (int i = 0; peers != null && i < peers.length(); i++) {
                spared += spare(builder, peers.getString(i));
            }
            Core.say(this, "java: kept " + spared + " node addresses off the tunnel");

            JSONArray lan = p.optJSONArray("lan");
            for (int i = 0; lan != null && i < lan.length(); i++) {
                String[] cut = lan.getString(i).split("/");
                builder.excludeRoute(new IpPrefix(InetAddress.getByName(cut[0]), Integer.parseInt(cut[1])));
            }
            builder.addRoute(p.getString("dns"), 32);
            Core.say(this, "java: local networks stay off the tunnel: " + lan);

            builder.setMtu(p.getInt("mtu"));
            builder.setSession("qd");
            builder.setBlocking(true);
            builder.setConfigureIntent(openIntent());

            if (p.optBoolean("carveOut")) {
                JSONArray include = p.optJSONArray("include");
                int taken = 0;
                for (int i = 0; include != null && i < include.length(); i++) {
                    if (allow(builder, include.getString(i))) {
                        taken++;
                    }
                }
                if (taken == 0) {
                    builder.addAllowedApplication(getPackageName());
                }
            } else {
                JSONArray exclude = p.optJSONArray("exclude");
                for (int i = 0; exclude != null && i < exclude.length(); i++) {
                    deny(builder, exclude.getString(i));
                }
            }

            ParcelFileDescriptor pfd = builder.establish();
            if (pfd == null) {
                Core.say(this, "java: establish refused");
                return -1;
            }
            held = pfd;

            Network under = carrier;
            if (under != null) {
                setUnderlyingNetworks(new Network[]{under});
            }
            Core.say(this, "java: established under " + under + " mtu=" + p.getInt("mtu"));
            return pfd.detachFd();
        } catch (Exception e) {
            Log.e(TAG, "establish", e);
            return -1;
        }
    }

    private Network underlying() {
        Network under = carrier;
        if (under != null) {
            return under;
        }
        ConnectivityManager net = getSystemService(ConnectivityManager.class);
        if (net == null) {
            return null;
        }
        Network active = net.getActiveNetwork();
        Network best = null;
        int rank = -1;
        for (Network one : net.getAllNetworks()) {
            NetworkCapabilities caps = net.getNetworkCapabilities(one);
            if (caps == null || !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                    || !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)) {
                continue;
            }
            int score = (caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED) ? 2 : 0)
                    + (one.equals(active) ? 1 : 0);
            if (score > rank) {
                best = one;
                rank = score;
            }
        }
        return best;
    }

    boolean bind(int socket) {
        Network under = underlying();
        if (under == null) {
            boolean open = held == null;
            Core.say(this, "java: bind fd=" + socket + " no network outside the tunnel, "
                    + (open ? "left unbound" : "refused so it does not loop into the tunnel"));
            return open;
        }
        ParcelFileDescriptor copy = null;
        try {
            copy = ParcelFileDescriptor.fromFd(socket);
            under.bindSocket(copy.getFileDescriptor());
            return true;
        } catch (Exception e) {
            Core.say(this, "java: bind fd=" + socket + " to " + under + " failed: " + e);
            Log.e(TAG, "bind socket", e);
            return false;
        } finally {
            if (copy != null) {
                try {
                    copy.close();
                } catch (Exception ignored) {
                }
            }
        }
    }

    String lookup(String host) {
        Network under = underlying();
        if (under == null) {
            Core.say(this, "java: lookup " + host + " no carrier");
            return "";
        }
        try {
            StringBuilder out = new StringBuilder();
            for (InetAddress at : under.getAllByName(host)) {
                if (out.length() > 0) {
                    out.append(',');
                }
                out.append(at.getHostAddress());
            }
            Core.say(this, "java: lookup " + host + " via " + under + " -> " + out);
            return out.toString();
        } catch (Exception e) {
            Core.say(this, "java: lookup " + host + " via " + under + " failed: " + e);
            return "";
        }
    }

    private int spare(Builder builder, String host) {
        int kept = 0;
        try {
            for (InetAddress at : InetAddress.getAllByName(host)) {
                builder.excludeRoute(new IpPrefix(at, at instanceof Inet6Address ? 128 : 32));
                kept++;
            }
        } catch (Exception e) {
            return kept;
        }
        return kept;
    }

    private boolean allow(Builder builder, String pkg) {
        try {
            builder.addAllowedApplication(pkg);
            return true;
        } catch (Exception e) {
            return false;
        }
    }

    private void deny(Builder builder, String pkg) {
        try {
            builder.addDisallowedApplication(pkg);
        } catch (Exception ignored) {
        }
    }

    void teardown() {
        held = null;
    }

    void note(String text) {
        update(text);
    }

    String owner(int proto, String source, int sourcePort, String target, int targetPort) {
        try {
            ConnectivityManager net = getSystemService(ConnectivityManager.class);
            if (net == null) {
                return "";
            }

            int uid = net.getConnectionOwnerUid(proto,
                    new InetSocketAddress(InetAddress.getByName(source), sourcePort),
                    new InetSocketAddress(InetAddress.getByName(target), targetPort));
            if (uid == Process.INVALID_UID) {
                return "";
            }

            String[] named = getPackageManager().getPackagesForUid(uid);
            if (named == null || named.length == 0) {
                return "";
            }
            return named[0];
        } catch (Exception e) {
            return "";
        }
    }

    private void bringUp(long request) {
        turns.execute(new Runnable() {
            @Override
            public void run() {
                if (request != 0 && !Boot.active(request)) {
                    return;
                }
                if (Core.up()) {
                    Boot.finish(TunnelService.this, request, true);
                    return;
                }
                Core.turning(TunnelService.this, true);
                try {
                    Client client = Core.client(TunnelService.this);
                    if (request != 0 && !Boot.active(request)) {
                        return;
                    }
                    client.connect();
                    if (request != 0 && !Boot.active(request)) {
                        client.disconnect();
                        return;
                    }
                    if (!client.running()) {
                        return;
                    }
                    Core.readExit(TunnelService.this);
                    Core.mark(TunnelService.this, true, client.node());
                    startWatch();
                } catch (Exception e) {
                    Log.e(TAG, "bring up", e);
                    String plain = Core.plain(e.getMessage());
                    Core.say(TunnelService.this, "java: connect failed: " + e.getMessage());
                    Core.mark(TunnelService.this, false, "");
                    update(plain.isEmpty() ? getString(R.string.disconnected) : plain);
                    showNote();
                } finally {
                    Boot.finish(TunnelService.this, request, Core.up());
                    Core.turning(TunnelService.this, false);
                }
            }
        });
    }

    private void startWatch() {
        Thread previous = watch;
        if (previous != null) {
            previous.interrupt();
        }

        watch = new Thread(new Runnable() {
            @Override
            public void run() {
                PowerManager power = getSystemService(PowerManager.class);
                while (!Thread.currentThread().isInterrupted() && Core.up()) {
                    try {
                        if (power != null && !power.isInteractive()) {
                            Thread.sleep(10000);
                            continue;
                        }
                        Client client = Core.client(TunnelService.this);
                        int ping = (int) client.ping();
                        JSONObject s = new JSONObject(client.statsJSON());

                        String node = client.node();
                        Core.label(TunnelService.this,
                                node + (ping >= 0 ? " · " + ping + " ms" : ""));
                        update(node
                                + (ping >= 0 ? " · " + ping + " ms" : " · " + getString(R.string.no_reply))
                                + " · ↑" + human(s.optLong("bytesOut"))
                                + " ↓" + human(s.optLong("bytesIn")));
                    } catch (InterruptedException stopped) {
                        return;
                    } catch (Exception e) {
                        Log.e(TAG, "watch", e);
                    }

                    try {
                        Thread.sleep(10000);
                    } catch (InterruptedException stopped) {
                        return;
                    }
                }
            }
        });
        watch.setDaemon(true);
        watch.start();
    }

    static String human(long n) {
        String[] units = Core.text(R.string.units).split(" ");
        double v = n;
        int i = 0;
        while (v >= 1024 && i < units.length - 1) {
            v /= 1024;
            i++;
        }
        return i == 0 ? String.format("%.0f %s", v, units[i])
                : String.format("%.1f %s", v, units[i]);
    }

    private void bringDown() {
        Thread ticking = watch;
        if (ticking != null) {
            ticking.interrupt();
            watch = null;
        }

        Core.mark(this, false, "");
        held = null;
        showNote();

        new Thread(new Runnable() {
            @Override
            public void run() {
                Core.turning(TunnelService.this, true);
                try {
                    Core.client(TunnelService.this).disconnect();
                } catch (Exception e) {
                    Log.e(TAG, "stopping", e);
                } finally {
                    Core.turning(TunnelService.this, false);
                }
            }
        }).start();
    }

    static void refreshNote(android.content.Context context) {
        TunnelService running = live;
        if (running != null) {
            running.showNote();
            return;
        }
        Notes.post(context);
    }

    private boolean showNote() {
        try {
            if (Build.VERSION.SDK_INT >= 34) {
                startForeground(Notes.ID, Notes.build(this),
                        ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
            } else {
                startForeground(Notes.ID, Notes.build(this));
            }
            return true;
        } catch (Exception e) {
            Log.e(TAG, "foreground", e);
            return false;
        }
    }

    private PendingIntent openIntent() {
        Intent open = new Intent(this, MainActivity.class);
        open.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_CLEAR_TOP);
        return PendingIntent.getActivity(this, 0, open,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);
    }

    private String saidNode = "";

    private void update(String text) {
        String node = text.split(" · ", 2)[0];
        if (!node.equals(saidNode)) {
            saidNode = node;
            Core.say(this, "state: " + text);
        }
    }
}
