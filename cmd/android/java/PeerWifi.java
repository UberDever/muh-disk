package org.gioui;

import android.content.Context;
import android.net.ConnectivityManager;
import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.NetworkRequest;
import android.system.Os;
import android.system.OsConstants;

import java.net.InetAddress;
import java.nio.charset.StandardCharsets;

public final class PeerWifi extends ConnectivityManager.NetworkCallback {
    private static PeerWifi observer;
    private static int owners;
    private final ConnectivityManager manager;
    private final long generation;
    // A newly enforced VPN can change this UID's binding permission even
    // when the same Wi-Fi network and link addresses remain visible.
    private final ConnectivityManager.NetworkCallback policy = new ConnectivityManager.NetworkCallback() {
        @Override public void onAvailable(Network network) { policyChanged(generation); }
        @Override public void onLost(Network network) { policyChanged(generation); }
    };

    private PeerWifi(Context context) {
        manager = context.getSystemService(ConnectivityManager.class);
        generation = reset();
    }

    static NetworkRequest physicalNetwork() {
        return new NetworkRequest.Builder()
                .addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
                .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
                .build();
    }

    public static synchronized void acquire(Context context) {
        if (observer == null) {
            PeerWifi next = new PeerWifi(context);
            next.manager.registerDefaultNetworkCallback(next.policy);
            try {
                // Include accessible LANs without internet access.
                next.manager.registerNetworkCallback(physicalNetwork(), next);
            } catch (RuntimeException err) {
                next.manager.unregisterNetworkCallback(next.policy);
                throw err;
            }
            observer = next;
        }
        owners++;
    }

    static synchronized void release() {
        if (--owners != 0) return;
        PeerWifi old = observer;
        observer = null;
        // Android may already have queued callbacks for the old registration.
        // Invalidate them before allowing a new observer to acquire ownership.
        reset();
        try {
            old.manager.unregisterNetworkCallback(old);
        } finally {
            old.manager.unregisterNetworkCallback(old.policy);
        }
    }

    @Override public void onCapabilitiesChanged(Network network, NetworkCapabilities caps) {
        capabilities(generation, network.getNetworkHandle(),
                caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) && !caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR),
                caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN),
                caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN));
    }

    @Override public void onLinkPropertiesChanged(Network network, LinkProperties props) {
        String iface = props.getInterfaceName();
        StringBuilder ips = new StringBuilder();
        for (LinkAddress link : props.getLinkAddresses()) {
            int unusable = OsConstants.IFA_F_TENTATIVE | OsConstants.IFA_F_DADFAILED | OsConstants.IFA_F_DEPRECATED;
            if ((link.getFlags() & unusable) == 0) {
                ips.append(link.getAddress().getHostAddress()).append('\n');
            }
        }
        StringBuilder dns = new StringBuilder();
        for (InetAddress server : props.getDnsServers()) {
            dns.append(server.getHostAddress()).append('\n');
        }
        addresses(generation, network.getNetworkHandle(), iface == null ? 0 : Os.if_nametoindex(iface),
                (iface == null ? "" : iface).getBytes(StandardCharsets.UTF_8),
                ips.toString().getBytes(StandardCharsets.UTF_8), dns.toString().getBytes(StandardCharsets.UTF_8),
                props.isPrivateDnsActive() || props.getPrivateDnsServerName() != null);
    }

    @Override public void onBlockedStatusChanged(Network network, boolean blocked) {
        allowed(generation, network.getNetworkHandle(), !blocked);
    }

    @Override public void onLost(Network network) {
        lost(generation, network.getNetworkHandle());
    }

    private static native long reset();
    private static native void policyChanged(long generation);
    private static native void capabilities(long generation, long handle, boolean wifi, boolean vpn, boolean notVpn);
    private static native void addresses(long generation, long handle, int ifindex, byte[] iface, byte[] addresses, byte[] dns, boolean privateDns);
    private static native void allowed(long generation, long handle, boolean allowed);
    private static native void lost(long generation, long handle);
}
