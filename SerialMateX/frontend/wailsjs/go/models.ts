export namespace main {

export class DeviceConfig {
    id: string;
    name: string;
    kind: string;
    port: string;
    baudRate: number;
    dataBits: number;
    stopBits: number;
    parity: string;
    host: string;
    sshPort: number;
    user: string;
    password: string;
    cmdSet: string;

	    static createFrom(source: any = {}) {
	        return new DeviceConfig(source);
	    }

	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
        this.id = source["id"];
        this.name = source["name"];
        this.kind = source["kind"];
        this.port = source["port"];
        this.baudRate = source["baudRate"];
        this.dataBits = source["dataBits"];
        this.stopBits = source["stopBits"];
        this.parity = source["parity"];
        this.host = source["host"];
        this.sshPort = source["sshPort"];
        this.user = source["user"];
        this.password = source["password"];
        this.cmdSet = source["cmdSet"];
	    }
	}

	export class DeviceInfo {
    id: string;
    name: string;
    kind: string;
    address: string;
    connected: boolean;
    connecting: boolean;
    bufferBytes: number;
    active: boolean;
    detail: string;
    error: string;
    cmdSet: string;

	    static createFrom(source: any = {}) {
	        return new DeviceInfo(source);
	    }

	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
        this.id = source["id"];
        this.name = source["name"];
        this.kind = source["kind"];
        this.address = source["address"];
        this.connected = source["connected"];
        this.connecting = source["connecting"];
        this.bufferBytes = source["bufferBytes"];
        this.active = source["active"];
        this.detail = source["detail"];
        this.error = source["error"];
        this.cmdSet = source["cmdSet"];
	    }
	}

	
	export class AutoCmd {
	    type: string;
	    number: number;
	    text: string;
	
	    static createFrom(source: any = {}) {
	        return new AutoCmd(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.type = source["type"];
	        this.number = source["number"];
	        this.text = source["text"];
	    }
	}
	export class AutoCmdSet {
	    name: string;
	    path: string;
	    count: number;
	    active: boolean;
	    builtin: boolean;
	
	    static createFrom(source: any = {}) {
	        return new AutoCmdSet(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.path = source["path"];
	        this.count = source["count"];
	        this.active = source["active"];
	        this.builtin = source["builtin"];
	    }
	}
	export class PwrDevice {
	    name: string;
	    port: string;
	    powerOn: string;
	    powerOff: string;
	
	    static createFrom(source: any = {}) {
	        return new PwrDevice(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.port = source["port"];
	        this.powerOn = source["powerOn"];
	        this.powerOff = source["powerOff"];
	    }
	}
	export class TaskConfig {
	    saveLog: boolean;
	    savePower: boolean;
	    initialState: boolean;
	    abnormalPause: boolean;
	    waitSeconds: number;
	    delaySeconds: number;
	    runCount: number;
	    pingEnable: boolean;
	    pingIP: string;
	    cmdTest: boolean;
	    showNotes: boolean;
	
	    static createFrom(source: any = {}) {
	        return new TaskConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.saveLog = source["saveLog"];
	        this.savePower = source["savePower"];
	        this.initialState = source["initialState"];
	        this.abnormalPause = source["abnormalPause"];
	        this.waitSeconds = source["waitSeconds"];
	        this.delaySeconds = source["delaySeconds"];
	        this.runCount = source["runCount"];
	        this.pingEnable = source["pingEnable"];
	        this.pingIP = source["pingIP"];
	        this.cmdTest = source["cmdTest"];
	        this.showNotes = source["showNotes"];
	    }
	}
	export class TaskRunOptions {
	    deviceName: string;
	    eol: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskRunOptions(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.deviceName = source["deviceName"];
	        this.eol = source["eol"];
	    }
	}
	export class TaskRuntime {
	    running: boolean;
	    paused: boolean;
	    round: number;
	    runCount: number;
	    normalCount: number;
	    powerOn: boolean;
	    current: string;
	    phase: string;
	    countdown: number;
	    countdownTo: string;
	    cmdIndex: number;
	    cmdPhase: string;
	    cmdCountdown: number;
	    logPath: string;
	    csvPath: string;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskRuntime(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.running = source["running"];
	        this.paused = source["paused"];
	        this.round = source["round"];
	        this.runCount = source["runCount"];
	        this.normalCount = source["normalCount"];
	        this.powerOn = source["powerOn"];
	        this.current = source["current"];
	        this.phase = source["phase"];
	        this.countdown = source["countdown"];
	        this.countdownTo = source["countdownTo"];
	        this.cmdIndex = source["cmdIndex"];
	        this.cmdPhase = source["cmdPhase"];
	        this.cmdCountdown = source["cmdCountdown"];
	        this.logPath = source["logPath"];
	        this.csvPath = source["csvPath"];
	        this.message = source["message"];
	    }
	}

}

export namespace time {
	
	export class Time {
	
	
	    static createFrom(source: any = {}) {
	        return new Time(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	
	    }
	}

}

export namespace updater {
	
	export class UpdateInfo {
	    available: boolean;
	    currentVersion: string;
	    latestVersion: string;
	    releaseNotes: string;
	    downloadUrl: string;
	    assetSize: number;
	
	    static createFrom(source: any = {}) {
	        return new UpdateInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.available = source["available"];
	        this.currentVersion = source["currentVersion"];
	        this.latestVersion = source["latestVersion"];
	        this.releaseNotes = source["releaseNotes"];
	        this.downloadUrl = source["downloadUrl"];
	        this.assetSize = source["assetSize"];
	    }
	}

}

