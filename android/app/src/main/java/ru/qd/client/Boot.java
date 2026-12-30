package ru.qd.client;

import android.app.ActivityManager;
import android.app.ApplicationExitInfo;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.net.VpnService;
import android.os.Build;
import android.os.SystemClock;

public class Boot extends BroadcastReceiver {

    private static final String SHELF = "upkeep";
    private static final String RESUME = "resume";
    private static final String SOURCE = "sourceTime";
    private static final String SESSION = "session";
    static final String REQUEST = "ru.qd.client.RESUME";
    private static long pending;
    private static boolean claimed;
    private static boolean fromActivity;

    private static long installed(Context context) {
        try {
            return context.getPackageManager().getPackageInfo(context.getPackageName(), 0).lastUpdateTime;
        } catch (PackageManager.NameNotFoundException e) {
            return -1;
        }
    }

    private static boolean stoppedAfter(Context context, long updated) {
        if (Build.VERSION.SDK_INT < 34) {
            return false;
        }
        ActivityManager manager = context.getSystemService(ActivityManager.class);
        for (ApplicationExitInfo exit : manager.getHistoricalProcessExitReasons(null, 0, 1)) {
            if (exit.getTimestamp() > updated && exit.getReason() == ApplicationExitInfo.REASON_USER_REQUESTED) {
                return true;
            }
        }
        return false;
    }

    static synchronized void remember(Context context, int session) {
        pending = 0;
        context.getSharedPreferences(SHELF, Context.MODE_PRIVATE).edit()
                .putBoolean(RESUME, Core.up()).putLong(SOURCE, installed(context))
                .putInt(SESSION, session).commit();
    }

    static synchronized boolean current(Context context, int session) {
        return context.getSharedPreferences(SHELF, Context.MODE_PRIVATE)
                .getInt(SESSION, session) == session;
    }

    static synchronized void cancel(Context context) {
        pending = 0;
        context.getSharedPreferences(SHELF, Context.MODE_PRIVATE).edit()
                .remove(RESUME).remove(SOURCE).remove(SESSION).apply();
    }

    static synchronized boolean claim(long request) {
        if (request == 0 || request != pending || claimed) {
            return false;
        }
        claimed = true;
        return true;
    }

    static synchronized boolean active(long request) {
        return request != 0 && request == pending;
    }

    static synchronized void finish(Context context, long request, boolean connected) {
        if (!active(request)) {
            return;
        }
        pending = 0;
        if (connected || fromActivity) {
            cancel(context);
        }
    }

    static synchronized boolean resume(Context context, boolean replaced) {
        SharedPreferences shelf = context.getSharedPreferences(SHELF, Context.MODE_PRIVATE);
        if (!shelf.getBoolean(RESUME, false)) {
            if (replaced) {
                cancel(context);
            }
            return false;
        }
        if (pending != 0 && (replaced || claimed)) {
            return true;
        }
        try {
            long now = installed(context);
            long before = shelf.getLong(SOURCE, 0);
            if (!replaced && (before < 0 || now <= 0 || before == now)) {
                return false;
            }
            if (now > 0 && stoppedAfter(context, now)) {
                cancel(context);
                return false;
            }
            if (replaced) {
                shelf.edit().putLong(SOURCE, 0).apply();
            }
            if (Core.up() || Core.turning() || VpnService.prepare(context) != null) {
                cancel(context);
                return false;
            }
            Intent start = new Intent(context, TunnelService.class);
            start.setAction(TunnelService.ACTION_START);
            pending = SystemClock.elapsedRealtimeNanos();
            claimed = false;
            fromActivity = !replaced;
            start.putExtra(REQUEST, pending);
            if (context.startForegroundService(start) != null) {
                return true;
            }
        } catch (RuntimeException e) {
            Core.say(context, "java: tunnel not resumed after update: " + e);
        }
        pending = 0;
        if (!replaced) {
            cancel(context);
        }
        return false;
    }

    @Override
    public void onReceive(Context context, Intent intent) {
        String action = intent == null ? null : intent.getAction();
        if (Intent.ACTION_MY_PACKAGE_REPLACED.equals(action)) {
            if (!resume(context, true)) {
                Notes.wake(context);
            }
            return;
        }
        if (Intent.ACTION_BOOT_COMPLETED.equals(action)) {
            Notes.wake(context);
        }
    }
}
