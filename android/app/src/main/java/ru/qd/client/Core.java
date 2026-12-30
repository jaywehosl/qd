package ru.qd.client;

import android.annotation.SuppressLint;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.net.VpnService;
import android.os.Build;
import android.provider.Settings;

import org.json.JSONObject;

import qdmobile.Client;
import qdmobile.Host;
import qdmobile.Protector;
import qdmobile.Qdmobile;

public final class Core {

    static final boolean ONLY_TCP = false;

    static {
        Qdmobile.setZone(java.util.TimeZone.getDefault().getID());
    }

    private static volatile Client client;
    private static volatile Context app;
    private static volatile boolean up;
    private static volatile String where = "";
    private static volatile boolean exit;
    private static volatile boolean mayExit;
    private static volatile boolean turning;
    private static volatile boolean ready;

    private Core() {
    }

    private static final Host HOST = new Host() {
        @Override
        public byte[] seal(String binding, byte[] data) throws Exception {
            return DeviceVault.seal(binding, data);
        }

        @Override
        public byte[] unseal(String binding, byte[] data) throws Exception {
            return DeviceVault.unseal(binding, data);
        }

        @Override
        public long establish(String plan) {
            TunnelService live = TunnelService.current();
            return live == null ? -1 : live.establish(plan);
        }

        @Override
        public void teardown() {
            TunnelService live = TunnelService.current();
            if (live != null) {
                live.teardown();
            }
        }

        @Override
        public void note(String text) {
            TunnelService live = TunnelService.current();
            if (live != null) {
                live.note(text);
            }
        }

        @Override
        public String owner(long proto, String source, long sourcePort,
                            String target, long targetPort) {
            TunnelService live = TunnelService.current();
            if (live == null) {
                return "";
            }
            return live.owner((int) proto, source, (int) sourcePort, target, (int) targetPort);
        }

        @Override
        public boolean install(String path) {
            Context context = app;
            return context != null && Updater.install(context, path);
        }

        @Override
        public boolean raise() {
            Context context = app;
            if (context == null) {
                return false;
            }
            if (VpnService.prepare(context) != null) {
                MainActivity face = MainActivity.live;
                return face != null && face.consent();
            }
            return turn(context, TunnelService.ACTION_START);
        }

        @Override
        public void lower() {
            Context context = app;
            if (context != null) {
                turn(context, TunnelService.ACTION_STOP);
            }
        }

        @Override
        public String apps() {
            return Apps.json(app);
        }

        @Override
        public void changed() {
            Context context = app;
            if (context != null) {
                readExit(context);
                TunnelService.refreshNote(context);
                TileService.refresh();
                Widget.refresh(context);
            }
        }
    };

    private static boolean turn(Context context, String action) {
        Intent ask = new Intent(context, TunnelService.class);
        ask.setAction(action);
        try {
            context.startService(ask);
            return true;
        } catch (Exception e) {
            return false;
        }
    }

    private static final Protector PROTECTOR = new Protector() {
        @Override
        public boolean protect(long socket) {
            TunnelService live = TunnelService.current();
            if (live == null || !live.protect((int) socket)) {
                return false;
            }
            return live.bind((int) socket);
        }

        @Override
        public String lookup(String host) {
            TunnelService live = TunnelService.current();
            return live == null ? "" : live.lookup(host);
        }
    };

    public static void say(Context context, String text) {
        Client live = client;
        if (live == null) {
            return;
        }
        try {
            live.say(text);
        } catch (Exception ignored) {
        }
    }

    @SuppressLint("HardwareIds")
    public static synchronized Client client(Context context) throws Exception {
        if (client == null) {
            app = context.getApplicationContext();
            String id = Settings.Secure.getString(
                    context.getContentResolver(), Settings.Secure.ANDROID_ID);
            client = Qdmobile.open(
                    context.getFilesDir().getAbsolutePath(),
                    HOST, PROTECTOR,
                    id == null ? "unknown" : id,
                    Build.MODEL,
                    Build.MANUFACTURER + " " + Build.MODEL);

            client.verbose(true);
            client.onlyTCP(ONLY_TCP);
        }
        return client;
    }


    public static boolean exitOn() {
        return exit;
    }

    public static boolean mayExit() {
        return mayExit;
    }

    public static boolean ready() {
        return ready;
    }

    public static void readExit(Context context) {
        try {
            Client client = client(context);
            ready = client.imported();
            JSONObject state = new JSONObject(client.stateJSON());
            exit = state.optBoolean("egress");
            mayExit = state.optBoolean("allowExit");
        } catch (Exception ignored) {
        }
    }
    public static boolean up() {
        return up;
    }

    public static String where() {
        return where;
    }

    public static String plain(String raw) {
        if (raw != null && raw.contains("stopped before the tunnel came up")) {
            return "";
        }
        switch (raw == null ? "" : raw) {
            case "C101": return text(R.string.fault_c101);
            case "C102": return text(R.string.fault_c102);
            case "C103": return text(R.string.fault_c103);
            case "C104": return text(R.string.fault_c104);
            case "C105": return text(R.string.fault_c105);
            case "C106": return text(R.string.fault_c106);
            case "C201": return text(R.string.fault_c201);
            case "C202": return text(R.string.fault_c202);
            case "C203": return text(R.string.fault_c203);
            case "C204": return text(R.string.fault_c204);
            case "C205": return text(R.string.fault_c205);
            case "C206": return text(R.string.fault_c206);
            case "C207": return text(R.string.fault_c207);
            case "C208": return text(R.string.fault_c208);
            case "C209": return text(R.string.fault_c209);
            case "C210": return text(R.string.fault_c210);
            case "C211": return text(R.string.fault_c211);
            case "C212": return text(R.string.fault_c212);
            case "C213": return text(R.string.fault_c213);
            case "C301": return text(R.string.fault_c301);
            case "C302": return text(R.string.fault_c302);
            case "C401": return text(R.string.fault_c401);
            case "C402": return text(R.string.fault_c402);
            case "C403": return text(R.string.fault_c403);
            default: return text(R.string.fault_c100);
        }
    }

    static String text(int id, Object... args) {
        Context context = app;
        return context == null ? "" : context.getString(id, args);
    }

    public static boolean turning() {
        return turning;
    }

    public static void turning(Context context, boolean on) {
        turning = on;
        repaint(context);
    }

    public static void repaint(Context context) {
        TunnelService.refreshNote(context);
        TileService.refresh();
        Widget.refresh(context);
        MainActivity.poke();
    }

    public static void label(Context context, String label) {
        if (label.equals(where)) {
            return;
        }
        where = label;
        TunnelService.refreshNote(context);
        TileService.refresh();
        Widget.refresh(context);
    }

    public static void mark(Context context, boolean running, String label) {
        up = running;
        where = label == null ? "" : label;

        try {
            android.service.quicksettings.TileService.requestListeningState(
                    context, new ComponentName(context, TileService.class));
        } catch (Exception ignored) {
        }
        repaint(context);
    }
}
